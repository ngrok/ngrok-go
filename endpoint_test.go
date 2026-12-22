package ngrok

import (
	"bufio"
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"golang.ngrok.com/ngrok/v2/internal/testutil/ngroktest"
	"golang.ngrok.com/ngrok/v2/internal/tlstest"
	"golang.ngrok.com/ngrok/v2/internal/tunnel/proto"
)

const testClientAddr = "203.0.113.7:4321"

// acceptFrom opens a client connection to l through sess, and returns the
// client's side and the side that l accepted.
func acceptFrom(t *testing.T, l EndpointListener, sess *ngroktest.Session) (client, accepted net.Conn) {
	t.Helper()

	client = sess.DialEndpoint(l.ID(), testClientAddr)
	accepted, err := l.Accept()
	require.NoError(t, err)
	// Close can fail here: t.Context ends before the cleanups run, and that
	// closes the agent's session.
	t.Cleanup(func() { _ = accepted.Close() })
	return client, accepted
}

// assertCarriesTraffic sends data both ways over a new connection to l.
func assertCarriesTraffic(t *testing.T, l EndpointListener, sess *ngroktest.Session) {
	t.Helper()

	client, accepted := acceptFrom(t, l, sess)
	for _, dir := range []struct{ from, to net.Conn }{{client, accepted}, {accepted, client}} {
		_, err := io.WriteString(dir.from, "hello")
		require.NoError(t, err)
		buf := make([]byte, 5)
		_, err = io.ReadFull(dir.to, buf)
		require.NoError(t, err)
		assert.Equal(t, "hello", string(buf))
	}
}

// Every endpoint type has its own code to translate options, so each must send
// every option to the service.
func TestListenSendsEndpointOptions(t *testing.T) {
	const policy = `{"on_http_request":[]}`
	for _, tc := range []struct {
		url   string
		proto string
		opts  any
	}{
		{"http://app.ngrok.test", "http", &proto.HTTPEndpoint{URL: "http://app.ngrok.test", TrafficPolicy: policy}},
		{"https://app.ngrok.test", "https", &proto.HTTPEndpoint{URL: "https://app.ngrok.test", TrafficPolicy: policy}},
		{"tcp://1.tcp.ngrok.test:1234", "tcp", &proto.TCPEndpoint{URL: "tcp://1.tcp.ngrok.test:1234", TrafficPolicy: policy}},
		{"tls://app.ngrok.test", "tls", &proto.TLSEndpoint{URL: "tls://app.ngrok.test", TrafficPolicy: policy}},
	} {
		t.Run(tc.proto, func(t *testing.T) {
			a, sess := connectAgent(t, ngroktest.NewServer(t))

			l, err := a.Listen(t.Context(),
				WithURL(tc.url),
				WithName("my-endpoint"),
				WithDescription("my description"),
				WithMetadata("my metadata"),
				WithBindings("internal"),
				WithPoolingEnabled(true),
				WithTrafficPolicy(policy),
			)
			require.NoError(t, err)

			bind := sess.NextBind()
			assert.Equal(t, tc.proto, bind.Proto)
			assert.Equal(t, tc.opts, bind.Opts)
			assert.Equal(t, proto.BindExtra{
				Name:           "my-endpoint",
				Description:    "my description",
				Metadata:       "my metadata",
				Bindings:       []string{"internal"},
				PoolingEnabled: true,
			}, bind.Extra)

			assert.Equal(t, "my-endpoint", l.Name())
			assert.Equal(t, "my description", l.Description())
			assert.Equal(t, "my metadata", l.Metadata())
			assert.Equal(t, []string{"internal"}, l.Bindings())
			assert.True(t, l.PoolingEnabled())
			assert.Equal(t, policy, l.TrafficPolicy())
			assert.Equal(t, tc.url, l.URL().String())
			assert.Equal(t, tc.proto, l.Protocol())
		})
	}
}

// The package-level functions connect the default agent on first use.
func TestPackageLevelListenAndForward(t *testing.T) {
	srv := ngroktest.NewServer(t)
	original := DefaultAgent
	t.Cleanup(func() { DefaultAgent = original })
	DefaultAgent = newTestAgent(t, srv)

	l, err := Listen(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "https://assigned-1.ngrok.test", l.URL().String(), "the service assigns a URL")
	assert.Equal(t, "assigned-1.ngrok.test", l.Addr().String())
	assert.Equal(t, "bind-1", l.ID())
	assert.Equal(t, "tn_1", l.TunnelID())
	assert.Equal(t, ngroktest.AgentSessionID, l.TunnelSessionID())
	assert.Same(t, DefaultAgent, l.Agent())

	f, err := Forward(t.Context(), WithUpstream("http://localhost:80"))
	require.NoError(t, err)
	assert.Equal(t, "https://assigned-2.ngrok.test", f.URL().String())

	srv.NextSession()
	assert.False(t, srv.HasSession(), "both endpoints share one session")
}

func TestListenRejectsInvalidURL(t *testing.T) {
	a, _ := connectAgent(t, ngroktest.NewServer(t))
	for name, tc := range map[string]struct{ url, err string }{
		"malformed":          {"https://bad host", "invalid URL format"},
		"unsupported scheme": {"ftp://app.ngrok.test", "unsupported endpoint URL scheme: ftp"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := a.Listen(t.Context(), WithURL(tc.url))
			require.ErrorContains(t, err, tc.err)
			assert.Empty(t, a.Endpoints())
		})
	}
}

func TestListenRefusedByServiceReturnsErrorCode(t *testing.T) {
	srv := ngroktest.NewServer(t)
	srv.OnBind = func(_ proto.Bind, resp *proto.BindResp) {
		resp.Error = "The endpoint is already online.\n\nERR_NGROK_334"
	}
	a, _ := connectAgent(t, srv)

	_, err := a.Listen(t.Context())

	var ngrokErr Error
	require.ErrorAs(t, err, &ngrokErr)
	assert.Equal(t, "ERR_NGROK_334", ngrokErr.Code())
	assert.Empty(t, a.Endpoints())
}

func TestListenerAcceptsClientConnections(t *testing.T) {
	a, sess := connectAgent(t, ngroktest.NewServer(t))
	l, err := a.Listen(t.Context(), WithURL("tcp://1.tcp.ngrok.test:1234"))
	require.NoError(t, err)

	assertCarriesTraffic(t, l, sess)

	_, accepted := acceptFrom(t, l, sess)
	assert.Equal(t, testClientAddr, accepted.RemoteAddr().String(), "RemoteAddr is the client, not ngrok")
}

func TestConnectionForUnknownEndpointIsClosed(t *testing.T) {
	a, sess := connectAgent(t, ngroktest.NewServer(t))
	l, err := a.Listen(t.Context())
	require.NoError(t, err)

	_, err = io.ReadAll(sess.DialEndpoint("no-such-endpoint", testClientAddr))
	require.NoError(t, err, "the agent closes the connection")

	assertCarriesTraffic(t, l, sess)
}

func TestListenerTerminatesTLS(t *testing.T) {
	cert, err := tlstest.CreateCertificate()
	require.NoError(t, err)
	config := &tls.Config{Certificates: []tls.Certificate{*cert}}
	a, sess := connectAgent(t, ngroktest.NewServer(t))
	l, err := a.Listen(t.Context(), WithURL("tls://app.ngrok.test"), WithAgentTLSTermination(config))
	require.NoError(t, err)
	assert.Same(t, config, l.AgentTLSTermination())

	client, accepted := acceptFrom(t, l, sess)
	written := make(chan error, 1)
	go func() {
		_, err := io.WriteString(tls.Client(client, &tls.Config{InsecureSkipVerify: true}), "hello")
		written <- err
	}()

	buf := make([]byte, 5)
	_, err = io.ReadFull(accepted, buf)
	require.NoError(t, err)
	assert.Equal(t, "hello", string(buf))
	require.NoError(t, <-written)
	require.NoError(t, accepted.Close())
}

func TestCloseListenerUnbindsOnlyThatEndpoint(t *testing.T) {
	a, sess := connectAgent(t, ngroktest.NewServer(t))
	closing, err := a.Listen(t.Context())
	require.NoError(t, err)
	staying, err := a.Listen(t.Context())
	require.NoError(t, err)

	require.NoError(t, closing.Close())

	assert.Equal(t, closing.ID(), sess.NextUnbind())
	closing.Wait()
	_, err = closing.Accept()
	assert.Error(t, err)
	assert.Equal(t, []Endpoint{staying}, a.Endpoints())
	assertCarriesTraffic(t, staying, sess)
}

// The service can close an endpoint, for example when a user deletes it. The
// listener reports why, and the session's other endpoints keep working.
func TestServiceStopsEndpoint(t *testing.T) {
	a, sess := connectAgent(t, ngroktest.NewServer(t))
	stopped, err := a.Listen(t.Context())
	require.NoError(t, err)
	staying, err := a.Listen(t.Context())
	require.NoError(t, err)

	sess.StopEndpoint(stopped.ID(), "The endpoint was deleted.", "ERR_NGROK_999")

	_, err = stopped.Accept()
	var ngrokErr Error
	require.ErrorAs(t, err, &ngrokErr)
	assert.Equal(t, "ERR_NGROK_999", ngrokErr.Code())
	assert.ErrorContains(t, err, "The endpoint was deleted.")
	assert.ErrorContains(t, err, "https://ngrok.com/docs/errors/err_ngrok_999")
	assertCarriesTraffic(t, staying, sess)
}

func TestForwardProxiesRequestsToUpstream(t *testing.T) {
	rec := &eventRecorder{}
	a, sess := connectAgent(t, ngroktest.NewServer(t), WithEventHandler(rec.record))
	f, err := a.Forward(t.Context(), WithUpstream(bodyServer(t, "from upstream")))
	require.NoError(t, err)

	client := sess.DialEndpoint(f.ID(), testClientAddr)
	body, err := (&edgeConn{conn: client, r: bufio.NewReader(client)}).get()
	require.NoError(t, err)
	assert.Equal(t, "from upstream", body)
	require.NoError(t, client.Close())

	rec.waitFor(t, EventTypeConnectionClosed)
	assert.Equal(t, testClientAddr, eventsOf[*EventConnectionOpened](rec)[0].RemoteAddr)
	requests := eventsOf[*EventHTTPRequestComplete](rec)
	require.Len(t, requests, 1)
	assert.Equal(t, http.StatusOK, requests[0].StatusCode)

	require.NoError(t, f.Close())
	assert.Equal(t, f.ID(), sess.NextUnbind())
	f.Wait()
}

func TestEndpointsListsAForwarderOnceUntilItCloses(t *testing.T) {
	a, _ := connectAgent(t, ngroktest.NewServer(t))
	closing, err := a.Forward(t.Context(), WithUpstream("http://localhost:80"))
	require.NoError(t, err)
	staying, err := a.Forward(t.Context(), WithUpstream("http://localhost:80"))
	require.NoError(t, err)
	assert.Equal(t, []Endpoint{closing, staying}, a.Endpoints())

	require.NoError(t, closing.Close())

	assert.Equal(t, []Endpoint{staying}, a.Endpoints())
}

func TestForwardSendsProxyProtoVersion(t *testing.T) {
	proxyProto := func(opts any) proto.ProxyProto {
		switch opts := opts.(type) {
		case *proto.HTTPEndpoint:
			return opts.ProxyProto
		case *proto.TCPEndpoint:
			return opts.ProxyProto
		case *proto.TLSEndpoint:
			return opts.ProxyProto
		}
		return -1
	}
	a, sess := connectAgent(t, ngroktest.NewServer(t))
	for _, endpointURL := range []string{"https://app.ngrok.test", "tcp://1.tcp.ngrok.test:1234", "tls://app.ngrok.test"} {
		for version, want := range map[ProxyProtoVersion]proto.ProxyProto{
			"":           proto.ProxyProtoNone,
			ProxyProtoV1: proto.ProxyProtoV1,
			ProxyProtoV2: proto.ProxyProtoV2,
		} {
			f, err := a.Forward(t.Context(),
				WithUpstream("tcp://localhost:80", WithUpstreamProxyProto(version)), WithURL(endpointURL))
			require.NoError(t, err)
			assert.Equal(t, version, f.ProxyProtocol())
			assert.Equal(t, want, proxyProto(sess.NextBind().Opts), "%s with version %q", endpointURL, version)
		}
	}

	_, err := a.Forward(t.Context(), WithUpstream("tcp://localhost:80", WithUpstreamProxyProto("v3")))
	require.ErrorContains(t, err, "unsupported proxy protocol: v3")
}

func TestUpdateSendsOnlyChangedFields(t *testing.T) {
	srv := ngroktest.NewServer(t)
	srv.OnPatch = func(req proto.PatchTunnelState, resp *proto.PatchTunnelStateResp) {
		if req.TrafficPolicy != nil {
			resp.Error = "The policy is invalid.\n\nERR_NGROK_2201"
		}
	}
	a, sess := connectAgent(t, srv)
	f, err := a.Forward(context.Background(), WithUpstream("http://localhost:80"), WithMetadata("unchanged"))
	require.NoError(t, err)
	u := f.(UpdateableEndpointForwarder)

	desc := "new description"
	require.NoError(t, u.Update(t.Context(), nil, &desc, nil, nil, nil))
	assert.Equal(t, proto.PatchTunnelState{TunnelID: f.TunnelID(), Description: &desc}, sess.NextPatch())
	assert.Equal(t, desc, f.Description())
	assert.Equal(t, "unchanged", f.Metadata())

	policy := "nonsense"
	require.ErrorContains(t, u.Update(t.Context(), nil, nil, nil, nil, &policy), "ERR_NGROK_2201")
	assert.Empty(t, f.TrafficPolicy(), "a refused update changes nothing")
}
