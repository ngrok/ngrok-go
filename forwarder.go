package ngrok

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// EndpointForwarder is an Endpoint that forwards traffic to an upstream service.
type EndpointForwarder interface {
	Endpoint

	// UpstreamProtocol returns the protocol used to communicate with the upstream server.
	// This differs from UpstreamURL().Scheme if http2 is used.
	UpstreamProtocol() string

	// UpstreamURL returns the URL that the endpoint forwards its traffic to.
	UpstreamURL() url.URL

	// UpstreamTLSClientConfig returns the TLS client configuration used for upstream connections.
	UpstreamTLSClientConfig() *tls.Config

	// ProxyProtocol returns the PROXY protocol version used for the endpoint.
	// Returns a ProxyProtoVersion or empty string if not enabled.
	ProxyProtocol() ProxyProtoVersion
}

// UpdateableEndpointForwarder is implemented by EndpointForwarder types that support
// live updates to the upstream URL and mutable metadata fields. Use a type assertion
// to access it:
//
//	u, ok := forwarder.(ngrok.UpdateableEndpointForwarder)
type UpdateableEndpointForwarder interface {
	EndpointForwarder

	// UpdateUpstream atomically updates the upstream URL that connections are forwarded to.
	// Connections already in progress are not affected. Only new connections use the new URL.
	UpdateUpstream(u url.URL)

	// Update applies a partial update to the endpoint's mutable metadata fields
	// and propagates the change to the ngrok backend over the active session.
	Update(ctx context.Context, name, description, metadata *string, poolingEnabled *bool, trafficPolicy *string) error
}

// UpstreamSetter is implemented by EndpointForwarder types that can replace
// their upstream while running. Use a type assertion to access it:
//
//	s, ok := forwarder.(ngrok.UpstreamSetter)
type UpstreamSetter interface {
	// SetUpstream replaces the upstream URL, dialer, and TLS client config
	// that new connections use. Connections already in progress keep the
	// upstream they started with.
	//
	// The upstream protocol and the PROXY protocol version are fixed when
	// Forward opens the endpoint. SetUpstream returns an error and changes
	// nothing if u is nil, if u asks for different values, or if u's address
	// is not a valid URL.
	SetUpstream(u *Upstream) error
}

// endpointForwarder implements the EndpointForwarder interface.
type endpointForwarder struct {
	baseEndpoint
	listener *endpointListener
	// upstream is replaced whole, never changed in place. Each connection
	// loads it once, so a connection never mixes two upstreams. Writers hold
	// mu.
	upstream         atomic.Pointer[upstreamTarget]
	upstreamProtocol string
	proxyProtocol    ProxyProtoVersion
}

// upstreamTarget is where a forwarder sends a connection.
type upstreamTarget struct {
	url             *url.URL
	dialer          Dialer // nil: the SDK dials
	tlsClientConfig *tls.Config
}

// Start begins forwarding connections from the listener to the upstream URL
func (e *endpointForwarder) start(ctx context.Context) {
	go e.forwardLoop(ctx)
}

// forwardLoop is the main loop that forwards connections
func (e *endpointForwarder) forwardLoop(ctx context.Context) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	for {
		select {
		case <-ctx.Done():
			// Context cancelled, exit the loop
			return
		default:
			// Accept connection with TLS termination already handled by the listener
			conn, err := e.listener.Accept()
			if err != nil {
				// Signal done if accept fails
				e.signalDone()
				return
			}

			// Handle the connection in a goroutine
			go func() {
				e.handleConnection(ctx, conn)
			}()
		}
	}
}

// handleConnection processes a single connection
func (e *endpointForwarder) handleConnection(ctx context.Context, conn net.Conn) {
	start := time.Now()
	remoteAddr := conn.RemoteAddr().String()

	e.emitConnectionEvent(newConnectionOpened(e, remoteAddr))

	proxyConn := &countingConn{Conn: conn}
	target := e.upstream.Load()

	if e.isHTTP(target) {
		e.httpServe(proxyConn, target)
		e.emitConnectionEvent(newConnectionClosed(e, remoteAddr, time.Since(start), proxyConn.bytesRead.Load(), proxyConn.bytesWritten.Load()))
	} else {
		backend, err := e.connectToBackend(ctx, target)
		if err != nil {
			conn.Close() //nolint:errcheck
			e.emitConnectionEvent(newConnectionClosed(e, remoteAddr, time.Since(start), 0, 0))
			return
		}
		backendConn := &countingConn{Conn: backend}
		e.join(proxyConn, backendConn)
		e.emitConnectionEvent(newConnectionClosed(e, remoteAddr, time.Since(start), proxyConn.bytesRead.Load(), backendConn.bytesRead.Load()))
	}
}

func (e *endpointForwarder) emitConnectionEvent(evt Event) {
	if a, ok := e.agent.(*agent); ok {
		a.emitEvent(evt)
	}
}

// isHTTP reports whether connections are proxied as HTTP. Both the endpoint and
// the upstream must speak HTTP: a tcp or tls endpoint carries raw bytes even
// when its upstream URL has an http scheme, and parsing those bytes as HTTP
// stalls the connection.
func (e *endpointForwarder) isHTTP(target *upstreamTarget) bool {
	return isHTTPScheme(e.endpointURL.Scheme) && isHTTPScheme(target.url.Scheme)
}

func isHTTPScheme(scheme string) bool {
	switch strings.ToLower(scheme) {
	case "http", "https":
		return true
	default:
		return false
	}
}

type countingConn struct {
	net.Conn
	bytesRead    atomic.Int64
	bytesWritten atomic.Int64
}

func (c *countingConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.bytesRead.Add(int64(n))
	return n, err
}

func (c *countingConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	c.bytesWritten.Add(int64(n))
	return n, err
}

// connectToBackend establishes a connection to the target
func (e *endpointForwarder) connectToBackend(ctx context.Context, target *upstreamTarget) (net.Conn, error) {
	u := target.url

	// Parse host and port from URL
	host := u.Hostname()
	port := u.Port()
	if port == "" {
		// Default ports based on scheme
		switch {
		case usesTLS(u.Scheme):
			port = "443"
		case strings.ToLower(u.Scheme) == "http":
			port = "80"
		default:
			port = "80" // Default fallback
		}
	}
	if host == "" {
		host = "localhost"
	}

	// Connect to the backend
	address := net.JoinHostPort(host, port)

	// Use custom dialer if provided, otherwise use default dialer
	dialer := target.dialer
	if dialer == nil {
		dialer = &net.Dialer{
			Timeout: 3 * time.Second,
		}
	}

	start := time.Now()
	conn, err := dialer.DialContext(ctx, "tcp", address)
	e.emitConnectionEvent(newUpstreamDialComplete(e, time.Since(start), err))
	if err != nil {
		return nil, err
	}

	// For HTTPS/TLS upstreams, establish TLS
	if usesTLS(u.Scheme) {
		config := &tls.Config{
			ServerName: u.Hostname(),
		}

		// Use custom TLS client config if provided
		if target.tlsClientConfig != nil {
			// Use the provided config as a base, but ensure ServerName is set
			config = target.tlsClientConfig.Clone()
			if config.ServerName == "" {
				config.ServerName = u.Hostname()
			}
		}

		// Add HTTP/2 support via ALPN if requested
		if e.usesHTTP2() {
			config.NextProtos = append(config.NextProtos, "h2", "http/1.1")
		}

		return &handshakeReportingConn{
			Conn: tls.Client(conn, config),
			report: func(d time.Duration, err error) {
				e.emitConnectionEvent(newUpstreamTLSHandshakeComplete(e, d, err))
			},
		}, nil
	}

	return conn, nil
}

// handshakeReportingConn runs the TLS handshake on the first Read or Write, as
// tls.Client does, and passes the duration and the result to report. Keep the
// handshake lazy. Inside join, a client that leaves before it sends data makes
// join close the connection, and the close ends a handshake that the upstream
// stalls.
type handshakeReportingConn struct {
	*tls.Conn
	report func(time.Duration, error)
	once   sync.Once
	err    error
}

func (c *handshakeReportingConn) handshake() error {
	c.once.Do(func() {
		start := time.Now()
		c.err = c.Handshake()
		c.report(time.Since(start), c.err)
	})
	return c.err
}

func (c *handshakeReportingConn) Read(p []byte) (int, error) {
	if err := c.handshake(); err != nil {
		return 0, err
	}
	return c.Conn.Read(p)
}

func (c *handshakeReportingConn) Write(p []byte) (int, error) {
	if err := c.handshake(); err != nil {
		return 0, err
	}
	return c.Conn.Write(p)
}

// join copies data bidirectionally between the two connections
func (e *endpointForwarder) join(left, right net.Conn) {
	wg := &sync.WaitGroup{}
	wg.Add(2)

	// Copy from left to right
	go func() {
		defer wg.Done()
		defer right.Close() //nolint:errcheck
		_, _ = io.Copy(right, left)
	}()

	// Copy from right to left
	go func() {
		defer wg.Done()
		defer left.Close() //nolint:errcheck
		_, _ = io.Copy(left, right)
	}()

	wg.Wait()
}

func (e *endpointForwarder) Close() error {
	return e.CloseWithContext(context.Background())
}

func (e *endpointForwarder) CloseWithContext(ctx context.Context) error {
	// Close via the listener
	err := e.listener.CloseWithContext(ctx)

	// The agent lists the forwarder, not its listener
	if a, ok := e.agent.(*agent); ok {
		a.removeEndpoint(e)
	}

	return wrapError(err)
}

// UpstreamProtocol returns the protocol used to communicate with the upstream server.
func (e *endpointForwarder) UpstreamProtocol() string {
	return e.upstreamProtocol
}

func (e *endpointForwarder) usesHTTP2() bool {
	return e.upstreamProtocol == upstreamProtocolHTTP2
}

// UpstreamURL returns the URL that the endpoint forwards its traffic to.
func (e *endpointForwarder) UpstreamURL() url.URL {
	return *e.upstream.Load().url
}

// UpdateUpstream changes the upstream URL and keeps the dialer and the TLS
// client config.
func (e *endpointForwarder) UpdateUpstream(u url.URL) {
	e.mu.Lock()
	defer e.mu.Unlock()
	next := *e.upstream.Load()
	next.url = &u
	e.upstream.Store(&next)
	e.updatedAt = time.Now()
}

func (e *endpointForwarder) SetUpstream(u *Upstream) error {
	if u == nil {
		return errors.New("upstream is nil")
	}
	proto, err := normalizeUpstreamProtocol(u.protocol)
	if err != nil {
		return err
	}
	if proto != e.upstreamProtocol {
		return fmt.Errorf("cannot change the upstream protocol of a running endpoint from %q to %q", e.upstreamProtocol, u.protocol)
	}
	if u.proxyProto != e.proxyProtocol {
		return fmt.Errorf("cannot change the PROXY protocol version of a running endpoint from %q to %q", e.proxyProtocol, u.proxyProto)
	}
	target, err := u.target()
	if err != nil {
		return err
	}

	e.mu.Lock()
	defer e.mu.Unlock()
	e.upstream.Store(target)
	e.updatedAt = time.Now()
	return nil
}

func (e *endpointForwarder) Update(ctx context.Context, name, description, metadata *string, poolingEnabled *bool, trafficPolicy *string) error {
	if a, ok := e.agent.(*agent); ok {
		if err := a.patchTunnelState(ctx, e.tunnelID, name, description, metadata, poolingEnabled, trafficPolicy); err != nil {
			return err
		}
	}
	e.update(name, description, metadata, poolingEnabled, trafficPolicy)
	return nil
}

// UpstreamTLSClientConfig returns the TLS client configuration used for upstream connections.
func (e *endpointForwarder) UpstreamTLSClientConfig() *tls.Config {
	return e.upstream.Load().tlsClientConfig
}

// ProxyProtocol returns the PROXY protocol version used for the endpoint.
func (e *endpointForwarder) ProxyProtocol() ProxyProtoVersion {
	return e.proxyProtocol
}

// usesTLS checks if the provided scheme uses TLS
func usesTLS(scheme string) bool {
	switch strings.ToLower(scheme) {
	case "https", "tls":
		return true
	default:
		return false
	}
}
