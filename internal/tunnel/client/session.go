package client

import (
	"encoding/binary"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"strconv"
	"sync"
	"time"

	"golang.ngrok.com/ngrok/v2/internal/tunnel/netx"
	"golang.ngrok.com/ngrok/v2/internal/tunnel/proto"

	"golang.ngrok.com/muxado/v2"
)

// Session is a higher-level client session interface. You will almost always prefer this over
// RawSession.
//
// Unlike RawSession, when you call Listen on a Session, you are returned
// a Tunnel object which can be used to accept new connections or close the
// remotely-bound listener.
//
// Session doesn't expose an Unlisten method, but rather expects you to call
// Close() on a returned Tunnel object. It also provides a convenience method
// for each protocol you can multiplex with.
type Session interface {
	// Auth begins a session with the remote server. You *must* call this before
	// calling any of the Listen functions.
	Auth(extra proto.AuthExtra) (proto.AuthResp, error)

	// Listen negotiates with the server to create a new remote listen for the
	// given protocol and options. It returns a *Tunnel on success from which
	// the caller can accept new connections over the listen.
	//
	// Applications will typically prefer to call the protocol-specific methods like
	// ListenHTTP, ListenTCP, etc.
	Listen(protocol string, opts any, extra proto.BindExtra, forwardsTo string, forwardsProto string) (Tunnel, error)

	// Listen negotiates with the server to create a new remote listen for the
	// given labels. It returns a *Tunnel on success from which the caller can
	// accept new connections over the listen.
	ListenLabel(labels map[string]string, metadata string, forwardsTo string, forwardsProto string) (Tunnel, error)

	// Convenience methods

	// ListenHTTP listens on a new HTTP endpoint
	ListenHTTP(opts *proto.HTTPEndpoint, extra proto.BindExtra, forwardsTo string, forwardsProto string) (Tunnel, error)

	// ListenHTTP listens on a new HTTPS endpoint
	ListenHTTPS(opts *proto.HTTPEndpoint, extra proto.BindExtra, forwardsTo string, forwardsProto string) (Tunnel, error)

	// ListenTCP listens on a remote TCP endpoint
	ListenTCP(opts *proto.TCPEndpoint, extra proto.BindExtra, forwardsTo string) (Tunnel, error)

	// ListenTLS listens on a remote TLS endpoint
	ListenTLS(opts *proto.TLSEndpoint, extra proto.BindExtra, forwardsTo string) (Tunnel, error)

	// PatchTunnelState sends a muxado request to the server to update mutable fields on a tunnel
	PatchTunnelState(tunnelID string, name, description, metadata *string, poolingEnabled *bool, trafficPolicy *string) error

	SrvInfo() (proto.SrvInfoResp, error)

	// Send a muxado heartbeat and record the latency
	Heartbeat() (time.Duration, error)

	// Latency updates
	Latency() <-chan time.Duration

	// Close the tunnel with this clientID, with an error that will be reported
	// from the tunnel's Accept() method.
	CloseTunnel(clientID string, err error) error

	// Closes the session
	Close() error
}

// The server can send a proxy for a new tunnel ID before the bind RPC
// returns. Closing done publishes the result to any waiting proxies.
type pendingBind struct {
	done   chan struct{}
	id     string
	tunnel *tunnel
}

type session struct {
	raw RawSession
	sync.RWMutex
	*slog.Logger
	tunnels map[string]*tunnel
	pending *pendingBind
	// unbind releases a tunnel wherever it is bound. A tunnel can be bound on
	// more sessions than the one that created it, and under a different id on
	// each, so it cannot unbind itself by id.
	unbind func(*tunnel) error
}

// NewSession starts a new go-tunnel client session running over the given
// muxado session.
func NewSession(logger *slog.Logger, mux muxado.Session, heartbeatConfig *muxado.HeartbeatConfig, handler SessionHandler) Session {
	logger = newLogger(logger)
	s := &session{
		raw:     newRawSession(mux, logger, heartbeatConfig, handler),
		Logger:  logger,
		tunnels: make(map[string]*tunnel),
	}
	s.unbind = func(t *tunnel) error {
		id, ok := s.idFor(t)
		if !ok {
			id = t.ID()
		}
		return s.unlisten(id)
	}

	go s.receive()
	return s
}

func (s *session) Auth(extra proto.AuthExtra) (resp proto.AuthResp, err error) {
	resp, err = s.raw.Auth("", extra)
	if err != nil {
		return
	}
	if resp.Error != "" {
		err = proto.StringError(resp.Error)
		return
	}
	return
}

func (s *session) Latency() <-chan time.Duration {
	return s.raw.Latency()
}

func (s *session) Heartbeat() (time.Duration, error) {
	return s.raw.Heartbeat()
}

func (s *session) Listen(protocol string, opts any, extra proto.BindExtra, forwardsTo string, forwardsProto string) (Tunnel, error) {
	resp, err := s.raw.Listen(protocol, opts, extra, "", forwardsTo, forwardsProto)
	if err != nil {
		return nil, err
	}

	// process application-level error
	if resp.Error != "" {
		return nil, proto.StringError(resp.Error)
	}

	// make tunnel
	t := newTunnel(resp, extra, s, forwardsTo, forwardsProto)

	// add to tunnel registry
	s.addTunnel(resp.ClientID, t)

	return t, nil
}

func (s *session) ListenLabel(labels map[string]string, metadata string, forwardsTo string, forwardsProto string) (Tunnel, error) {
	resp, err := s.raw.ListenLabel(labels, metadata, forwardsTo, forwardsProto)
	if err != nil {
		return nil, err
	}

	// process application-level error
	if resp.Error != "" {
		return nil, proto.StringError(resp.Error)
	}

	// make tunnel
	t := newTunnelLabel(resp, metadata, labels, s, forwardsTo, forwardsProto)

	// add to tunnel registry
	s.addTunnel(resp.ID, t)

	return t, nil
}

func (s *session) ListenHTTP(opts *proto.HTTPEndpoint, extra proto.BindExtra, forwardsTo string, forwardsProto string) (Tunnel, error) {
	return s.Listen("http", opts, extra, forwardsTo, forwardsProto)
}

func (s *session) ListenHTTPS(opts *proto.HTTPEndpoint, extra proto.BindExtra, forwardsTo string, forwardsProto string) (Tunnel, error) {
	return s.Listen("https", opts, extra, forwardsTo, forwardsProto)
}

func (s *session) ListenTCP(opts *proto.TCPEndpoint, extra proto.BindExtra, forwardsTo string) (Tunnel, error) {
	return s.Listen("tcp", opts, extra, forwardsTo, "")
}

func (s *session) ListenTLS(opts *proto.TLSEndpoint, extra proto.BindExtra, forwardsTo string) (Tunnel, error) {
	return s.Listen("tls", opts, extra, forwardsTo, "")
}

func (s *session) ListenSSH(opts *proto.SSHOptions, extra proto.BindExtra, forwardsTo string) (Tunnel, error) {
	return s.Listen("ssh", opts, extra, forwardsTo, "")
}

func (s *session) SrvInfo() (proto.SrvInfoResp, error) {
	return s.raw.SrvInfo()
}

func (s *session) PatchTunnelState(tunnelID string, name, description, metadata *string, poolingEnabled *bool, trafficPolicy *string) error {
	_, err := s.raw.PatchTunnelState(tunnelID, name, description, metadata, poolingEnabled, trafficPolicy)
	return err
}

func (s *session) CloseTunnel(clientId string, err error) error {
	t, ok := s.getTunnel(clientId)
	if !ok {
		return proto.StringError("no listener found for client id " + clientId)
	}
	t.CloseWithError(err)
	return nil
}

func (s *session) Close() error {
	return s.raw.Close()
}

func (s *session) receive() {
	// when we shut down, close all of the open tunnels
	defer func() {
		s.RLock()
		defer s.RUnlock()
		for _, t := range s.tunnels {
			go t.Close()
		}
	}()

	err := s.accept(s.raw)
	s.Info("accept failed", "err", err)
}

func (s *session) accept(raw RawSession) error {
	for {
		proxy, err := raw.Accept()
		if err != nil {
			return err
		}
		go s.handleProxy(proxy)
	}
}

func (s *session) handleProxy(proxy netx.LoggedConn) {
	proxyError := func(msg string, args ...any) {
		proxy.Error(msg, args...)
		proxy.Close()
	}

	// read out the proxy header
	var proxyHdr proto.ProxyHeader
	err := ReadProxyHeader(proxy, &proxyHdr)
	if err != nil {
		proxyError("error reading proxy header", "err", err)
		return
	}

	// find tunnel
	tunnel := s.proxyTunnel(proxyHdr.ID)
	if tunnel == nil {
		proxyError("no tunnel found for proxy", "id", proxyHdr.ID)
		return
	}

	tunnel.shut.RLock()
	defer tunnel.shut.RUnlock()

	// Wrap the proxy conn so it has a proper RemoteAddr()
	pconn := newProxyConn(proxy, proxyHdr)
	s.Logger.Debug("handling connection",
		"id", proxyHdr.ID,
		"client.addr", pconn.Conn.RemoteAddr(),
		"proxy.proto", proxyHdr.Proto,
		"proxy.remote_addr", proxy.RemoteAddr(),
		"proxy.local_addr", proxy.LocalAddr(),
	)

	// deliver proxy connection + wrap it so it has a proper RemoteAddr()
	tunnel.handleConn(pconn)
}

// Public so we can use it in lib/tunnel/server/functional_test.go
func ReadProxyHeader(proxy netx.LoggedConn, header *proto.ProxyHeader) error {
	var sz int64
	err := binary.Read(proxy, binary.LittleEndian, &sz)
	if err != nil {
		return err
	}

	dec := json.NewDecoder(io.LimitReader(proxy, sz))
	return dec.Decode(&header)
}

func (s *session) unlisten(bindID string) error {
	// delete tunnel
	s.delTunnel(bindID)

	// ask server to unlisten
	resp, err := s.raw.Unlisten(bindID)
	if err != nil {
		return err
	}

	if resp.Error != "" {
		err = proto.StringError(resp.Error)
		s.Error("server failed to unlisten tunnel", "err", err)
		return err
	}

	return nil
}

func (s *session) proxyTunnel(id string) *tunnel {
	s.RLock()
	t, pending := s.tunnels[id], s.pending
	s.RUnlock()

	// Only a miss can depend on the bind in progress.
	if t == nil && pending != nil {
		<-pending.done
		if pending.id == id {
			return pending.tunnel
		}
	}
	return t
}

func (s *session) getTunnel(id string) (t *tunnel, ok bool) {
	s.RLock()
	defer s.RUnlock()
	t, ok = s.tunnels[id]
	return
}

// idFor reports the id this leg bound t under. A tunnel can carry a different
// id on each leg, so unbinding it needs the leg's own.
func (s *session) idFor(t *tunnel) (string, bool) {
	s.RLock()
	defer s.RUnlock()
	for id, candidate := range s.tunnels {
		if candidate == t {
			return id, true
		}
	}
	return "", false
}

func (s *session) addTunnel(id string, t *tunnel) {
	s.Lock()
	defer s.Unlock()
	s.tunnels[id] = t
}

func (s *session) delTunnel(id string) {
	s.Lock()
	defer s.Unlock()
	delete(s.tunnels, id)
}

type proxyConn struct {
	netx.LoggedConn
	addr *net.TCPAddr
}

func newProxyConn(conn netx.LoggedConn, hdr proto.ProxyHeader) *ProxyConn {
	pconn := &proxyConn{LoggedConn: conn}

	ip, strport, err := net.SplitHostPort(hdr.ClientAddr)
	if err != nil {
		pconn.addr = &net.TCPAddr{
			IP:   net.ParseIP("0.0.0.0"),
			Port: 0,
		}
	}

	port, err := strconv.Atoi(strport)
	if err != nil {
		port = 0
	}

	pconn.addr = &net.TCPAddr{
		IP:   net.ParseIP(ip),
		Port: port,
	}

	return &ProxyConn{
		Header: hdr,
		Conn:   pconn,
	}
}

func (c *proxyConn) RemoteAddr() net.Addr {
	return c.addr
}
