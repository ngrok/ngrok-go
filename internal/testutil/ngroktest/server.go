// Package ngroktest provides an in-process stand-in for the ngrok service, so
// that tests can drive a real agent end to end without network access.
//
// The agent connects over TLS on localhost and speaks the real tunnel protocol.
// A test plays the ngrok edge through the [Session] of each connection: it
// reads the binds the agent requested, opens client connections to them, and
// sends the commands that the dashboard and API can send.
package ngroktest

import (
	"bufio"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"golang.ngrok.com/muxado/v2"
	"golang.ngrok.com/ngrok/v2/internal/tlstest"
	"golang.ngrok.com/ngrok/v2/internal/tunnel/proto"
)

// Values the server reports to every agent, unless OnAuth changes them.
const (
	Region         = "test-region"
	ClientID       = "client-id"
	AgentSessionID = "as_test"
	Cookie         = "session-cookie"
)

// timeout turns a missing message into a test failure instead of a hang.
const timeout = 10 * time.Second

// maxUnread is how many messages of one kind a test may leave unread.
const maxUnread = 16

// Server is a fake ngrok service. By default it accepts every request.
type Server struct {
	// OnAuth, OnBind and OnPatch change the reply to a request. Set them before
	// the agent connects.
	OnAuth  func(proto.Auth, *proto.AuthResp)
	OnBind  func(proto.Bind, *proto.BindResp)
	OnPatch func(proto.PatchTunnelState, *proto.PatchTunnelStateResp)

	tb       testing.TB
	listener net.Listener
	certPool *x509.CertPool
	sessions chan *Session

	accepting chan struct{}  // closed when acceptLoop returns
	serving   sync.WaitGroup // sessions and the requests they handle

	mu    sync.Mutex
	open  []*muxado.Heartbeat
	binds int
}

// NewServer starts a server that stops when the test ends.
func NewServer(tb testing.TB) *Server {
	tb.Helper()

	cert, err := tlstest.CreateCertificate()
	require.NoError(tb, err)
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	require.NoError(tb, err)
	pool := x509.NewCertPool()
	pool.AddCert(leaf)

	listener, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{*cert}})
	require.NoError(tb, err)

	s := &Server{
		tb:        tb,
		listener:  listener,
		certPool:  pool,
		sessions:  make(chan *Session, maxUnread),
		accepting: make(chan struct{}),
	}
	tb.Cleanup(s.close)
	go s.acceptLoop()
	return s
}

// Addr is the address for agents to connect to.
func (s *Server) Addr() string { return s.listener.Addr().String() }

// CertPool trusts the server's certificate.
func (s *Server) CertPool() *x509.CertPool { return s.certPool }

// NextSession waits for an agent to send its authentication, even one that
// OnAuth rejects. Each reconnect is a new session.
func (s *Server) NextSession() *Session {
	s.tb.Helper()
	return receive(s.tb, s.sessions, "an agent session")
}

// HasSession reports whether an agent sent its authentication and NextSession
// has not returned it yet.
func (s *Server) HasSession() bool { return len(s.sessions) > 0 }

// close waits for every goroutine that can report a failure, because reporting
// one after the test ends panics.
func (s *Server) close() {
	if err := s.listener.Close(); err != nil {
		s.tb.Errorf("close the fake server's listener: %v", err)
	}
	<-s.accepting // no connection can join s.open after this

	s.mu.Lock()
	open := s.open
	s.mu.Unlock()
	for _, mux := range open {
		_ = mux.Close() // fails only if the session already ended
	}
	s.serving.Wait()
}

func (s *Server) acceptLoop() {
	defer close(s.accepting)
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			return
		}
		// The heartbeat wrapper answers the agent's heartbeats.
		mux := muxado.NewHeartbeat(muxado.NewTypedStreamSession(muxado.Server(conn, nil)), nil, nil)
		s.mu.Lock()
		s.open = append(s.open, mux)
		s.mu.Unlock()

		sess := &Session{
			server:  s,
			mux:     mux,
			binds:   make(chan proto.Bind, maxUnread),
			unbinds: make(chan string, maxUnread),
			patches: make(chan proto.PatchTunnelState, maxUnread),
			metrics: make(chan []byte, maxUnread),
			closed:  make(chan struct{}),
		}
		s.serving.Go(sess.serve)
	}
}

// Session is the service's side of one agent connection.
type Session struct {
	// Auth is the message the agent authenticated with.
	Auth proto.Auth

	server  *Server
	mux     *muxado.Heartbeat
	binds   chan proto.Bind
	unbinds chan string
	patches chan proto.PatchTunnelState
	metrics chan []byte
	closed  chan struct{}
}

func (s *Session) serve() {
	defer close(s.closed)
	for {
		stream, err := s.mux.AcceptTypedStream()
		if err != nil {
			return
		}
		s.server.serving.Go(func() { s.handle(stream) })
	}
}

// handle answers one request from the agent. A failed read or write means that
// the agent hung up, and the test sees that as a missing message.
func (s *Session) handle(stream muxado.TypedStream) {
	defer stream.Close() //nolint:errcheck

	switch reqType := proto.ReqType(stream.StreamType()); reqType {
	case proto.AuthReq:
		reply(stream, s.auth)
	case proto.BindReq:
		reply(stream, s.bind)
	case proto.UnbindReq:
		reply(stream, func(req proto.Unbind) proto.UnbindResp {
			record(s.server.tb, s.unbinds, req.ClientID, "unbinds")
			return proto.UnbindResp{}
		})
	case proto.PatchTunnelStateReq:
		reply(stream, s.patch)
	case proto.SrvInfoReq:
		reply(stream, func(proto.SrvInfo) proto.SrvInfoResp {
			return proto.SrvInfoResp{Region: Region}
		})
	case proto.AgentMetricsReq:
		s.acceptMetrics(stream)
	default:
		s.server.tb.Errorf("agent sent request type %d, which the fake server cannot answer", reqType)
	}
}

func reply[Req, Resp any](stream io.ReadWriter, respond func(Req) Resp) {
	var req Req
	if err := json.NewDecoder(stream).Decode(&req); err != nil {
		return
	}
	_ = json.NewEncoder(stream).Encode(respond(req))
}

func (s *Session) auth(req proto.Auth) proto.AuthResp {
	s.Auth = req
	resp := proto.AuthResp{
		Version:  req.Version[0],
		ClientID: ClientID,
		Extra: proto.AuthRespExtra{
			Region:         Region,
			Cookie:         Cookie,
			AgentSessionID: AgentSessionID,
		},
	}
	if s.server.OnAuth != nil {
		s.server.OnAuth(req, &resp)
	}
	record(s.server.tb, s.server.sessions, s, "sessions")
	return resp
}

// bind grants what the agent asked for, and fills in the values that the
// service assigns.
func (s *Session) bind(req proto.Bind) proto.BindResp {
	if err := proto.UnpackProtoOpts(req.Proto, req.Opts, &req); err != nil {
		return proto.BindResp{Error: err.Error()}
	}

	s.server.mu.Lock()
	s.server.binds++
	n := s.server.binds
	s.server.mu.Unlock()

	resp := proto.BindResp{
		ClientID: req.ClientID,
		URL:      requestedURL(req.Opts),
		Proto:    req.Proto,
		Opts:     req.Opts,
		Extra: proto.BindRespExtra{
			Token:    fmt.Sprintf("token-%d", n),
			TunnelID: fmt.Sprintf("tn_%d", n),
		},
	}
	if resp.ClientID == "" {
		resp.ClientID = fmt.Sprintf("bind-%d", n)
	}
	if resp.URL == "" {
		resp.URL = fmt.Sprintf("%s://assigned-%d.ngrok.test", req.Proto, n)
	}
	if s.server.OnBind != nil {
		s.server.OnBind(req, &resp)
	}
	record(s.server.tb, s.binds, req, "binds")
	return resp
}

func requestedURL(opts any) string {
	switch opts := opts.(type) {
	case *proto.HTTPEndpoint:
		return opts.URL
	case *proto.TCPEndpoint:
		return opts.URL
	case *proto.TLSEndpoint:
		return opts.URL
	default:
		return ""
	}
}

func (s *Session) patch(req proto.PatchTunnelState) proto.PatchTunnelStateResp {
	var resp proto.PatchTunnelStateResp
	if s.server.OnPatch != nil {
		s.server.OnPatch(req, &resp)
	}
	record(s.server.tb, s.patches, req, "patches")
	return resp
}

// acceptMetrics reads one length-prefixed batch and sends it back as the
// result.
func (s *Session) acceptMetrics(stream io.ReadWriter) {
	r := bufio.NewReader(stream)
	size, err := binary.ReadUvarint(r)
	if err != nil {
		return
	}
	batch := make([]byte, size)
	if _, err := io.ReadFull(r, batch); err != nil {
		return
	}
	record(s.server.tb, s.metrics, batch, "metrics batches")
	_, _ = stream.Write(append(binary.AppendUvarint(nil, size), batch...))
}

// NextBind waits for the agent to open an endpoint.
func (s *Session) NextBind() proto.Bind {
	s.server.tb.Helper()
	return receive(s.server.tb, s.binds, "a bind")
}

// NextUnbind waits for the agent to close an endpoint, and returns its bind ID.
func (s *Session) NextUnbind() string {
	s.server.tb.Helper()
	return receive(s.server.tb, s.unbinds, "an unbind")
}

// NextPatch waits for the agent to update an endpoint.
func (s *Session) NextPatch() proto.PatchTunnelState {
	s.server.tb.Helper()
	return receive(s.server.tb, s.patches, "a patch")
}

// NextMetrics waits for the agent to send a metrics batch.
func (s *Session) NextMetrics() []byte {
	s.server.tb.Helper()
	return receive(s.server.tb, s.metrics, "a metrics batch")
}

// WaitClosed waits for the connection to the agent to end.
func (s *Session) WaitClosed() {
	s.server.tb.Helper()
	receive(s.server.tb, s.closed, "the session to close")
}

// Drop cuts the connection to the agent, as a network failure would.
func (s *Session) Drop() { _ = s.mux.Close() }

// DialEndpoint opens a connection from clientAddr to the endpoint with the
// given bind ID, and returns the client's side of it.
func (s *Session) DialEndpoint(bindID, clientAddr string) net.Conn {
	tb := s.server.tb
	tb.Helper()

	header, err := json.Marshal(proto.ProxyHeader{ID: bindID, ClientAddr: clientAddr})
	require.NoError(tb, err)
	conn := s.open(proto.ProxyReq)
	require.NoError(tb, binary.Write(conn, binary.LittleEndian, int64(len(header))))
	_, err = conn.Write(header)
	require.NoError(tb, err)
	return conn
}

// Command sends a request to the agent, such as a [proto.Stop], and decodes the
// agent's reply into resp.
func (s *Session) Command(reqType proto.ReqType, req, resp any) {
	tb := s.server.tb
	tb.Helper()

	stream := s.open(reqType)
	require.NoError(tb, json.NewEncoder(stream).Encode(req))
	require.NoError(tb, json.NewDecoder(stream).Decode(resp))
}

// StopEndpoint tells the agent that the service closed an endpoint. The agent
// sends no reply.
func (s *Session) StopEndpoint(bindID, message, errorCode string) {
	tb := s.server.tb
	tb.Helper()

	req := proto.StopTunnel{ClientID: bindID, Message: message, ErrorCode: errorCode}
	require.NoError(tb, json.NewEncoder(s.open(proto.StopTunnelReq)).Encode(req))
}

func (s *Session) open(reqType proto.ReqType) net.Conn {
	tb := s.server.tb
	tb.Helper()

	stream, err := s.mux.OpenTypedStream(muxado.StreamType(reqType))
	require.NoError(tb, err)
	tb.Cleanup(func() { _ = stream.Close() })
	require.NoError(tb, stream.SetDeadline(time.Now().Add(timeout)))
	return stream
}

// record keeps a message for the test to receive. It never blocks, so that a
// test that leaves messages unread still gets its replies.
func record[T any](tb testing.TB, ch chan<- T, v T, what string) {
	select {
	case ch <- v:
	default:
		tb.Errorf("the test left more than %d %s unread", maxUnread, what)
	}
}

func receive[T any](tb testing.TB, ch <-chan T, what string) T {
	tb.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(timeout):
		require.FailNow(tb, "timed out waiting for "+what)
		panic("unreachable")
	}
}
