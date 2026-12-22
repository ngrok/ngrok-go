package ngrok

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"golang.ngrok.com/ngrok/v2/internal/testutil/ngroktest"
	"golang.ngrok.com/ngrok/v2/internal/tunnel/proto"
	"golang.ngrok.com/ngrok/v2/rpc"
)

// newTestAgent returns an agent that connects to srv instead of ngrok.
func newTestAgent(t *testing.T, srv *ngroktest.Server, opts ...AgentOption) Agent {
	t.Helper()

	a, err := NewAgent(append([]AgentOption{
		WithAgentConnectURL(srv.Addr()),
		WithAgentConnectCAs(srv.CertPool()),
	}, opts...)...)
	require.NoError(t, err)
	t.Cleanup(func() { _ = a.Disconnect() })
	return a
}

// connectAgent connects an agent to srv and returns both ends of the session.
func connectAgent(t *testing.T, srv *ngroktest.Server, opts ...AgentOption) (Agent, *ngroktest.Session) {
	t.Helper()

	a := newTestAgent(t, srv, opts...)
	require.NoError(t, a.Connect(t.Context()))
	return a, srv.NextSession()
}

func TestConnectAuthenticatesWithAgentOptions(t *testing.T) {
	_, sess := connectAgent(t, ngroktest.NewServer(t),
		WithAuthtoken("secret-token"),
		WithAgentMetadata("agent-meta"),
		WithAgentID("agt_123"),
		WithClientInfo("my-app", "1.2.3", "comment"),
		WithHeartbeatInterval(time.Minute),
		WithHeartbeatTolerance(2*time.Minute),
	)

	auth := sess.Auth.Extra
	assert.Equal(t, "secret-token", auth.Authtoken.PlainText())
	assert.Equal(t, "agent-meta", auth.Metadata)
	assert.Equal(t, "agt_123", auth.AgentID)
	assert.EqualValues(t, "my-app", auth.ClientType)
	assert.Equal(t, "1.2.3", auth.Version)
	assert.Regexp(t, `^my-app/1\.2\.3 \(comment\) ngrok-go/\d`, auth.UserAgent)
	assert.Equal(t, int64(time.Minute), auth.HeartbeatInterval)
	assert.Equal(t, int64(2*time.Minute), auth.HeartbeatTolerance)
}

func TestSessionReportsServiceDetails(t *testing.T) {
	srv := ngroktest.NewServer(t)
	srv.OnAuth = func(_ proto.Auth, resp *proto.AuthResp) {
		resp.Extra.AccountName = "Acme"
		resp.Extra.PlanName = "Pro"
		resp.Extra.Banner = "Welcome"
		resp.Extra.DeprecationWarning = &proto.AgentVersionDeprecated{
			NextMin:  "9.9.9",
			NextDate: time.Date(2030, time.January, 2, 0, 0, 0, 0, time.UTC),
		}
	}
	var logs lockedBuffer
	before := time.Now()
	a, _ := connectAgent(t, srv, WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))

	sess, err := a.Session()
	require.NoError(t, err)
	assert.Equal(t, ngroktest.AgentSessionID, sess.ID())
	assert.Same(t, a, sess.Agent())
	assert.WithinRange(t, sess.StartedAt(), before, time.Now())

	details, ok := sess.(AgentSessionDetails)
	require.True(t, ok, "AgentSession must implement AgentSessionDetails")
	assert.Equal(t, "Acme", details.AccountName())
	assert.Equal(t, "Pro", details.PlanName())
	assert.Equal(t, ngroktest.Region, details.Region())
	assert.Equal(t, "Welcome", details.Banner())

	const warning = "Your agent is deprecated. Please update to 9.9.9 or later by 2030-01-02."
	require.Len(t, sess.Warnings(), 1)
	assert.EqualError(t, sess.Warnings()[0], warning)
	assert.Contains(t, logs.String(), warning, "the warning is logged too")
}

// lockedBuffer collects logs from the session goroutines.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestConnectionStateErrors(t *testing.T) {
	a := newTestAgent(t, ngroktest.NewServer(t), WithAutoConnect(false))

	_, err := a.Session()
	require.ErrorContains(t, err, "not connected")
	_, err = a.Listen(t.Context())
	require.ErrorContains(t, err, "not connected")
	_, err = a.Forward(t.Context(), WithUpstream("http://localhost:80"))
	require.ErrorContains(t, err, "not connected")
	require.NoError(t, a.Disconnect(), "disconnecting an idle agent does nothing")

	require.NoError(t, a.Connect(t.Context()))
	require.ErrorContains(t, a.Connect(t.Context()), "already connected")

	require.NoError(t, a.Disconnect())
	_, err = a.Session()
	require.ErrorContains(t, err, "not connected")
}

// The agent retries a rejected connect until the caller gives up, and then
// returns the ngrok error code.
func TestConnectRejectedReturnsErrorCode(t *testing.T) {
	srv := ngroktest.NewServer(t)
	srv.OnAuth = func(_ proto.Auth, resp *proto.AuthResp) {
		resp.Error = "The authtoken is invalid.\n\nERR_NGROK_105"
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	a := newTestAgent(t, srv, WithEventHandler(func(evt Event) {
		if evt.EventType() == EventTypeAgentDisconnected {
			cancel()
		}
	}))

	err := a.Connect(ctx)

	var ngrokErr Error
	require.ErrorAs(t, err, &ngrokErr)
	assert.Equal(t, "ERR_NGROK_105", ngrokErr.Code())
	assert.ErrorContains(t, err, "The authtoken is invalid.")
	_, err = a.Session()
	assert.Error(t, err)
}

// An agent must not send its authtoken to a server that it cannot verify.
func TestConnectRefusesUntrustedServer(t *testing.T) {
	srv := ngroktest.NewServer(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	a, err := NewAgent(
		WithAgentConnectURL(srv.Addr()), // trusts only the ngrok CA
		WithAuthtoken("secret-token"),
		WithEventHandler(func(Event) { cancel() }),
	)
	require.NoError(t, err)

	require.Error(t, a.Connect(ctx))
	assert.False(t, srv.HasSession(), "the agent authenticated with an untrusted server")
}

// The agent trusts srv only through the customizer, so it can connect only if
// the customizer's changes are used.
func TestTLSConfigCustomizerAppliesToConnect(t *testing.T) {
	srv := ngroktest.NewServer(t)
	a, err := NewAgent(
		WithAgentConnectURL(srv.Addr()),
		WithTLSConfig(func(c *tls.Config) { c.RootCAs = srv.CertPool() }),
	)
	require.NoError(t, err)
	// Disconnect can fail here: t.Context ends before the cleanups run, and
	// that closes the agent's session.
	t.Cleanup(func() { _ = a.Disconnect() })

	// Connect retries until its context ends.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	require.NoError(t, a.Connect(ctx))
}

func TestDisconnectClosesEndpoints(t *testing.T) {
	a, sess := connectAgent(t, ngroktest.NewServer(t))
	l, err := a.Listen(t.Context())
	require.NoError(t, err)
	require.Equal(t, []Endpoint{l}, a.Endpoints())

	require.NoError(t, a.Disconnect())

	sess.WaitClosed()
	l.Wait()
	_, err = l.Accept()
	assert.Error(t, err)
	assert.Empty(t, a.Endpoints())
}

func TestAgentReportsHeartbeats(t *testing.T) {
	rec := &eventRecorder{}
	a, _ := connectAgent(t, ngroktest.NewServer(t),
		// Long enough for the test to end between two heartbeats: muxado has a
		// data race if a session closes while it writes one.
		WithHeartbeatInterval(300*time.Millisecond),
		WithEventHandler(rec.record),
	)

	rec.waitFor(t, EventTypeAgentHeartbeatReceived)

	beat := eventsOf[*EventAgentHeartbeatReceived](rec)[0]
	assert.Same(t, a, beat.Agent)
	assert.Positive(t, beat.Latency)
}

func TestAgentSendsMetricsWhenTheServiceAcceptsThem(t *testing.T) {
	srv := ngroktest.NewServer(t)
	srv.OnAuth = func(_ proto.Auth, resp *proto.AuthResp) {
		resp.Extra.AgentMetrics = &proto.AgentMetricsSettings{IntervalMs: 1000, MaxBatchBytes: 512, MaxSamples: 8}
	}
	a, sess := connectAgent(t, srv)
	agentSess, err := a.Session()
	require.NoError(t, err)
	metrics := agentSess.(AgentSessionMetrics)

	settings, ok := metrics.MetricsSettings()
	require.True(t, ok)
	assert.Equal(t, MetricsSettings{Interval: time.Second, MaxBatchBytes: 512, MaxSamples: 8}, settings)

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	result, err := metrics.SendMetrics(ctx, []byte("batch"))
	require.NoError(t, err)
	assert.Equal(t, "batch", string(sess.NextMetrics()))
	assert.Equal(t, "batch", string(result), "the fake server echoes the batch")
}

// remoteCommands are the requests that the dashboard and API can send to an
// agent.
var remoteCommands = []struct {
	name        string
	reqType     proto.ReqType
	method      string
	endsSession bool
	unsupported func(proto.AuthExtra) *string
}{
	{"stop", proto.StopReq, rpc.StopAgentMethod, true, func(a proto.AuthExtra) *string { return a.StopUnsupportedError }},
	{"restart", proto.RestartReq, rpc.RestartAgentMethod, true, func(a proto.AuthExtra) *string { return a.RestartUnsupportedError }},
	{"update", proto.UpdateReq, rpc.UpdateAgentMethod, false, func(a proto.AuthExtra) *string { return a.UpdateUnsupportedError }},
}

func TestRemoteCommandRunsRPCHandler(t *testing.T) {
	for _, tc := range remoteCommands {
		t.Run(tc.name, func(t *testing.T) {
			var method, sessionID string
			_, sess := connectAgent(t, ngroktest.NewServer(t),
				WithRPCHandler(func(_ context.Context, s AgentSession, req rpc.Request) ([]byte, error) {
					method, sessionID = req.Method(), s.ID()
					return nil, nil
				}))
			require.NotNil(t, tc.unsupported(sess.Auth.Extra))
			assert.Empty(t, *tc.unsupported(sess.Auth.Extra), "the agent advertises support")

			var resp struct{ Error string }
			sess.Command(tc.reqType, struct{}{}, &resp)

			assert.Empty(t, resp.Error)
			assert.Equal(t, tc.method, method)
			assert.Equal(t, ngroktest.AgentSessionID, sessionID)
			if tc.endsSession {
				sess.WaitClosed()
			}
		})
	}
}

// A handler that refuses a command keeps the session, and the caller of the
// command sees why.
func TestRemoteCommandRefusedByRPCHandler(t *testing.T) {
	for _, tc := range remoteCommands {
		t.Run(tc.name, func(t *testing.T) {
			a, sess := connectAgent(t, ngroktest.NewServer(t),
				WithRPCHandler(func(context.Context, AgentSession, rpc.Request) ([]byte, error) {
					return nil, errors.New("not now")
				}))

			var resp struct{ Error string }
			sess.Command(tc.reqType, struct{}{}, &resp)

			assert.Equal(t, "not now", resp.Error)
			_, err := a.Listen(t.Context())
			assert.NoError(t, err, "the session still works")
		})
	}
}

func TestAgentWithoutRPCHandlerAdvertisesNoCommands(t *testing.T) {
	_, sess := connectAgent(t, ngroktest.NewServer(t))
	for _, tc := range remoteCommands {
		reason := tc.unsupported(sess.Auth.Extra)
		require.NotNil(t, reason, tc.name)
		assert.Contains(t, *reason, "has not defined a callback", tc.name)
	}
}

// After a network failure the agent must resume the same session and restore
// its endpoints under the same identity, or their public URLs would change.
func TestReconnectRestoresEndpoints(t *testing.T) {
	srv := ngroktest.NewServer(t)
	rec := &eventRecorder{}
	a, sess := connectAgent(t, srv, WithEventHandler(rec.record))
	l, err := a.Listen(t.Context(), WithURL("tcp://1.tcp.ngrok.test:1234"), WithMetadata("meta"))
	require.NoError(t, err)
	sess.NextBind()

	sess.Drop()

	resumed := srv.NextSession()
	assert.Equal(t, ngroktest.ClientID, resumed.Auth.ClientID)
	assert.Equal(t, ngroktest.Cookie, resumed.Auth.Extra.Cookie)
	bind := resumed.NextBind()
	assert.Equal(t, l.ID(), bind.ClientID)
	assert.Equal(t, "token-1", bind.Extra.Token, "the token proves ownership of the endpoint")
	assert.Equal(t, "meta", bind.Extra.Metadata)
	assert.Equal(t, "tcp://1.tcp.ngrok.test:1234", bind.Opts.(*proto.TCPEndpoint).URL)

	assertCarriesTraffic(t, l, resumed)
	require.Eventually(t, func() bool {
		return len(eventsOf[*EventAgentConnectSucceeded](rec)) == 2
	}, 5*time.Second, 5*time.Millisecond)
	drops := eventsOf[*EventAgentDisconnected](rec)
	require.Len(t, drops, 1)
	assert.Error(t, drops[0].Error)
}

// The service can refuse to restore an endpoint, for example while it still
// holds the old connection. The agent must try again.
func TestReconnectRetriesRefusedEndpoint(t *testing.T) {
	srv := ngroktest.NewServer(t)
	refusals := make(chan string, 1)
	srv.OnBind = func(_ proto.Bind, resp *proto.BindResp) {
		select {
		case resp.Error = <-refusals:
		default:
		}
	}
	a, sess := connectAgent(t, srv)
	l, err := a.Listen(t.Context())
	require.NoError(t, err)
	refusals <- "endpoint is still online"

	sess.Drop()

	srv.NextSession().WaitClosed()
	restored := srv.NextSession()
	restored.NextBind()
	assertCarriesTraffic(t, l, restored)
}

// socksProxy is a SOCKS5 proxy without authentication. It sends the target of
// each connection on the returned channel.
func socksProxy(t *testing.T) (string, <-chan string) {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })

	targets := make(chan string, 16)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close() //nolint:errcheck
				// Greeting: version, one method, no auth. Then a connect
				// request for an IPv4 address: 4 fixed bytes, IP, port.
				var greeting [3]byte
				var request [10]byte
				if _, err := io.ReadFull(conn, greeting[:]); err != nil {
					return
				}
				_, _ = conn.Write([]byte{5, 0})
				if _, err := io.ReadFull(conn, request[:]); err != nil {
					return
				}
				target := &net.TCPAddr{IP: request[4:8], Port: int(binary.BigEndian.Uint16(request[8:]))}
				targets <- target.String()
				backend, err := net.DialTCP("tcp", nil, target)
				if err != nil {
					return
				}
				defer backend.Close() //nolint:errcheck
				_, _ = conn.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
				go func() { _, _ = io.Copy(backend, conn) }()
				_, _ = io.Copy(conn, backend)
			}()
		}
	}()
	return "socks5://" + ln.Addr().String(), targets
}

// nextTarget waits for the next connection through a socksProxy.
func nextTarget(t *testing.T, targets <-chan string) string {
	t.Helper()

	select {
	case target := <-targets:
		return target
	case <-time.After(5 * time.Second):
		require.FailNow(t, "nothing connected through the proxy")
		return ""
	}
}

func TestConnectThroughProxy(t *testing.T) {
	srv := ngroktest.NewServer(t)
	proxyURL, targets := socksProxy(t)

	connectAgent(t, srv, WithProxyURL(proxyURL))

	assert.Equal(t, srv.Addr(), nextTarget(t, targets))
}

// The agent must reach the proxy directly every time, not through the dialer of
// an earlier connect.
func TestProxyIsUsedOncePerConnection(t *testing.T) {
	srv := ngroktest.NewServer(t)
	proxyURL, targets := socksProxy(t)
	a, _ := connectAgent(t, srv, WithProxyURL(proxyURL))
	assert.Equal(t, srv.Addr(), nextTarget(t, targets))

	_, err := a.(Diagnoser).Diagnose(t.Context(), "")
	require.NoError(t, err)
	assert.Equal(t, srv.Addr(), nextTarget(t, targets), "diagnose after connect")

	require.NoError(t, a.Disconnect())
	require.NoError(t, a.Connect(t.Context()))
	assert.Equal(t, srv.Addr(), nextTarget(t, targets), "second connect")
	assert.Empty(t, targets)
}

func TestDiagnoseThroughProxy(t *testing.T) {
	srv := ngroktest.NewServer(t)
	proxyURL, targets := socksProxy(t)
	a := newTestAgent(t, srv, WithProxyURL(proxyURL))

	result, err := a.(Diagnoser).Diagnose(t.Context(), "")

	require.NoError(t, err)
	assert.Equal(t, ngroktest.Region, result.Region)
	assert.Equal(t, srv.Addr(), result.Addr, "an empty address means the connect URL")
	assert.Equal(t, srv.Addr(), nextTarget(t, targets))
}

func TestInvalidProxyURL(t *testing.T) {
	for name, proxyURL := range map[string]string{
		"malformed":          "socks5://bad host",
		"unsupported scheme": "gopher://127.0.0.1:70",
	} {
		t.Run(name, func(t *testing.T) {
			a, err := NewAgent(WithProxyURL(proxyURL))
			require.NoError(t, err)

			require.ErrorContains(t, a.Connect(t.Context()), "proxy")
			_, err = a.(Diagnoser).Diagnose(t.Context(), "")
			require.ErrorContains(t, err, "proxy")
		})
	}
}
