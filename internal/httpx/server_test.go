package httpx

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// newTestServer returns a ServeConnServer backed by a trivial handler.
func newTestServer(t *testing.T) *ServeConnServer {
	t.Helper()

	return startServer(t, slog.New(slog.DiscardHandler), func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ok")
	})
}

// startServer runs a ServeConnServer until the test ends.
func startServer(t *testing.T, logger *slog.Logger, handler http.HandlerFunc) *ServeConnServer {
	t.Helper()

	server := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ErrorLog:          log.New(io.Discard, "", 0),
	}
	srv := NewServeConnServer(server, logger)
	go srv.ListenAndServe()              //nolint:errcheck
	t.Cleanup(func() { server.Close() }) //nolint:errcheck

	return srv
}

// serveOneConn drives a single connection through ServeConn: one request, then
// the client hangs up. It blocks until ServeConn returns.
func serveOneConn(t *testing.T, srv *ServeConnServer, ctx context.Context) {
	t.Helper()

	client, server := net.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		srv.ServeConn(ctx, server, nil) //nolint:errcheck
	}()

	if _, err := io.WriteString(client, "GET / HTTP/1.1\r\nHost: example.test\r\n\r\n"); err != nil {
		t.Fatalf("write request: %v", err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(client), nil)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		t.Fatalf("read body: %v", err)
	}
	resp.Body.Close() //nolint:errcheck
	client.Close()    //nolint:errcheck

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("ServeConn did not return after the connection closed")
	}
}

// waitForGoroutines polls until the goroutine count drops to within limit of
// base, and reports the final delta.
func waitForGoroutines(base, limit int) int {
	deadline := time.Now().Add(3 * time.Second)
	delta := runtime.NumGoroutine() - base
	for time.Now().Before(deadline) && delta > limit {
		time.Sleep(25 * time.Millisecond)
		delta = runtime.NumGoroutine() - base
	}
	return delta
}

// A background context has a nil Done() channel. A watcher goroutine parked on
// it would never wake, leaking one goroutine per connection served, forever.
func TestServeConnNoGoroutineLeakBackgroundCtx(t *testing.T) {
	srv := newTestServer(t)

	const n = 50
	base := runtime.NumGoroutine()
	for range n {
		serveOneConn(t, srv, context.Background())
	}

	if delta := waitForGoroutines(base, 10); delta > 10 {
		t.Errorf("leaked goroutines: count grew by %d after %d connections", delta, n)
	}
}

// A long-lived cancelable context is the other half of the leak: a watcher
// parked on ctx.Done() survives until that context is canceled, so a forwarder
// that lives for days accumulates one parked goroutine per connection served.
func TestServeConnNoGoroutineLeakLongLivedCtx(t *testing.T) {
	srv := newTestServer(t)

	// Deliberately NOT canceled until the test ends, standing in for a context
	// that lives as long as the endpoint.
	ctx := t.Context()

	const n = 50
	base := runtime.NumGoroutine()
	for range n {
		serveOneConn(t, srv, ctx)
	}

	if delta := waitForGoroutines(base, 10); delta > 10 {
		t.Errorf("leaked goroutines: count grew by %d after %d connections on one long-lived context", delta, n)
	}
}

// Canceling the context must release a connection that is sitting idle between
// keep-alive requests.
func TestServeConnCtxCancelReleasesIdleConn(t *testing.T) {
	srv := newTestServer(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	client, server := net.Pipe()
	defer client.Close() //nolint:errcheck

	done := make(chan struct{})
	go func() {
		defer close(done)
		srv.ServeConn(ctx, server, nil) //nolint:errcheck
	}()

	// One request, keep-alive, leaving the connection idle afterwards.
	if _, err := io.WriteString(client, "GET / HTTP/1.1\r\nHost: example.test\r\n\r\n"); err != nil {
		t.Fatalf("write request: %v", err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(client), nil)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close() //nolint:errcheck

	select {
	case <-done:
		t.Fatal("ServeConn returned while the connection was still usable")
	case <-time.After(100 * time.Millisecond):
	}

	cancel()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("ServeConn did not return after its context was canceled")
	}
}

// openConn passes a connection to ServeConn and sends one request on it. It
// returns the client side and the channel that receives ServeConn's result.
func openConn(t *testing.T, srv *ServeConnServer, ctx context.Context) (net.Conn, <-chan error) {
	t.Helper()

	client, server := net.Pipe()
	t.Cleanup(func() { client.Close() }) //nolint:errcheck
	if err := client.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- srv.ServeConn(ctx, server, nil) }()
	if _, err := io.WriteString(client, "GET / HTTP/1.1\r\nHost: example.test\r\n\r\n"); err != nil {
		t.Fatalf("write request: %v", err)
	}
	return client, served
}

func waitServed(t *testing.T, served <-chan error) error {
	t.Helper()

	select {
	case err := <-served:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("ServeConn did not return")
		return nil
	}
}

// Canceling the context must not cut off a response that is in progress.
func TestServeConnCtxCancelWaitsForRequestInFlight(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	finishRequest := sync.OnceFunc(func() { close(release) })
	defer finishRequest() // so that a failure does not leave the handler blocked
	srv := startServer(t, slog.New(slog.DiscardHandler), func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		<-release
		_, _ = io.WriteString(w, "finished")
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	client, served := openConn(t, srv, ctx)
	<-started
	cancel()
	select {
	case err := <-served:
		t.Fatalf("ServeConn returned while a request was in flight: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	finishRequest()

	resp, err := http.ReadResponse(bufio.NewReader(client), nil)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	defer resp.Body.Close() //nolint:errcheck
	if body, err := io.ReadAll(resp.Body); err != nil || string(body) != "finished" {
		t.Fatalf("got body %q, error %v", body, err)
	}
	if err := waitServed(t, served); err != nil {
		t.Fatalf("ServeConn: %v", err)
	}
}

func TestServeConnRejectsConnAfterClose(t *testing.T) {
	server := &http.Server{ReadHeaderTimeout: 5 * time.Second}
	srv := NewServeConnServer(server, slog.New(slog.DiscardHandler))
	if err := server.Close(); err != nil {
		t.Fatal(err)
	}
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		t.Fatalf("ListenAndServe: %v", err)
	}

	_, conn := net.Pipe()
	defer conn.Close() //nolint:errcheck
	if err := srv.ServeConn(context.Background(), conn, nil); !errors.Is(err, http.ErrServerClosed) {
		t.Fatalf("got %v, want http.ErrServerClosed", err)
	}
}

// net/http hides handler panics unless ErrorLog is set, so the server logs them
// itself. ReverseProxy panics with ErrAbortHandler in normal use, which must not
// look like an error.
func TestHandlerPanicIsLoggedAndEndsOnlyItsConn(t *testing.T) {
	for _, tc := range []struct {
		name     string
		panicVal any
		wantLog  string
	}{
		{"bug", "boom", "level=ERROR"},
		{"abort", http.ErrAbortHandler, "level=DEBUG"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer // slog serializes writes; read only after ServeConn returns
			logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
			srv := startServer(t, logger, func(http.ResponseWriter, *http.Request) { panic(tc.panicVal) })

			client, served := openConn(t, srv, context.Background())

			if n, err := client.Read(make([]byte, 1)); err != io.EOF {
				t.Fatalf("read %d bytes, error %v, want EOF", n, err)
			}
			if err := waitServed(t, served); err != nil {
				t.Fatalf("ServeConn: %v", err)
			}
			for line := range strings.Lines(logs.String()) {
				if strings.Contains(line, "panic") {
					if !strings.Contains(line, tc.wantLog) {
						t.Fatalf("got log %q, want %s", line, tc.wantLog)
					}
					return
				}
			}
			t.Fatalf("the panic is not in the log:\n%s", logs.String())
		})
	}
}
