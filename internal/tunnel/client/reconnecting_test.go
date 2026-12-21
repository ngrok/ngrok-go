package client

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"golang.ngrok.com/muxado/v2"
	"golang.ngrok.com/ngrok/v2/internal/tunnel/netx"
	"golang.ngrok.com/ngrok/v2/internal/tunnel/proto"
)

// Drop the first connection and let the test control the rebind replies.
func startRebind(t *testing.T, names ...string) (*muxado.Heartbeat, map[string]Tunnel, <-chan error) {
	t.Helper()
	first := newAgentMetricsSession(t, func(stream muxado.TypedStream) {
		var bind proto.StartTunnelWithLabel
		if json.NewDecoder(stream).Decode(&bind) == nil {
			_ = json.NewEncoder(stream).Encode(proto.StartTunnelWithLabelResp{ID: bind.Labels["name"]})
		}
	})
	client, server := net.Pipe()
	heartbeat := muxado.NewHeartbeatConfig()
	heartbeat.Tolerance = 5 * time.Second
	peer := muxado.NewHeartbeat(muxado.NewTypedStreamSession(muxado.Server(server, nil)), func(time.Duration, bool) {}, heartbeat)
	t.Cleanup(func() { peer.Close() })
	peer.Start()

	next := []RawSession{first, NewRawSession(slog.Default(), muxado.Client(client, nil), heartbeat, nil)}
	dial := func(uint32) (RawSession, error) {
		if len(next) == 0 {
			return nil, net.ErrClosed
		}
		raw := next[0]
		next = next[1:]
		return raw, nil
	}
	changes := make(chan error, 4)
	session := NewReconnectingSession(slog.Default(), dial, changes, func(Session, RawSession, uint32) (int, error) {
		return 1, nil
	})
	t.Cleanup(func() { session.Close() })
	require.NoError(t, <-changes)
	tunnels := make(map[string]Tunnel)
	for _, name := range names {
		tun, err := session.ListenLabel(map[string]string{"name": name}, "", "localhost:8080", "")
		require.NoError(t, err)
		tunnels[name] = tun
	}
	first.Close()
	require.Error(t, <-changes)
	return peer, tunnels, changes
}

func acceptRebind(t *testing.T, peer *muxado.Heartbeat) (muxado.TypedStream, string) {
	t.Helper()
	stream, err := peer.AcceptTypedStream()
	require.NoError(t, err)
	t.Cleanup(func() { stream.Close() })
	var bind proto.StartTunnelWithLabel
	require.NoError(t, json.NewDecoder(stream).Decode(&bind))
	return stream, bind.Labels["name"]
}

func TestHeartbeatDuringRebind(t *testing.T) {
	peer, _, changes := startRebind(t, "a")
	stream, _ := acceptRebind(t, peer)

	// Hold the bind response until the server gets its heartbeat back.
	_, ok := peer.Beat()
	require.True(t, ok, "server heartbeat timed out during rebind")
	require.NoError(t, json.NewEncoder(stream).Encode(proto.StartTunnelWithLabelResp{ID: "new"}))
	require.NoError(t, <-changes)
}

func TestProxyDuringRebind(t *testing.T) {
	peer, tunnels, changes := startRebind(t, "a", "b")
	first, name := acceptRebind(t, peer)
	require.NoError(t, json.NewEncoder(first).Encode(proto.StartTunnelWithLabelResp{ID: "new"}))
	second, _ := acceptRebind(t, peer)

	// Use the first tunnel's new ID before the second bind finishes.
	proxy, err := peer.OpenTypedStream(muxado.StreamType(proto.ProxyReq))
	require.NoError(t, err)
	defer proxy.Close()
	writeProxyHeader(t, proxy, "new")

	go func() {
		conn, err := tunnels[name].Accept()
		if err != nil {
			return
		}
		defer conn.Conn.Close()
		_, _ = io.WriteString(conn.Conn, "ok")
	}()
	require.NoError(t, proxy.SetReadDeadline(time.Now().Add(5*time.Second)))
	var reply [2]byte
	_, err = io.ReadFull(proxy, reply[:])
	require.NoError(t, err, "first tunnel did not serve traffic during rebind")
	require.Equal(t, "ok", string(reply[:]))

	require.NoError(t, json.NewEncoder(second).Encode(proto.StartTunnelWithLabelResp{ID: "other"}))
	require.NoError(t, <-changes)
}

func writeProxyHeader(t *testing.T, proxy net.Conn, id string) {
	t.Helper()
	header, err := json.Marshal(proto.ProxyHeader{ID: id})
	require.NoError(t, err)
	require.NoError(t, binary.Write(proxy, binary.LittleEndian, int64(len(header))))
	_, err = proxy.Write(header)
	require.NoError(t, err)
}

// Hold a bind until the server replies or the client closes the connection.
type delayedBind struct {
	fakeRaw
	reply chan string
}

func (r *delayedBind) ListenLabel(map[string]string, string, string, string) (proto.StartTunnelWithLabelResp, error) {
	id, ok := <-r.reply
	if !ok {
		return proto.StartTunnelWithLabelResp{}, net.ErrClosed
	}
	return proto.StartTunnelWithLabelResp{ID: id}, nil
}

func (r *delayedBind) Close() error {
	close(r.reply)
	return nil
}

func pendingReplay(t *testing.T) (*delayedBind, *leg, *tunnel, <-chan error) {
	t.Helper()
	raw := &delayedBind{reply: make(chan string)}
	s := testSession(nil)
	l := s.sessions[0]
	l.swapper.set(raw)
	tun := newTestTunnel("old")
	tun.labels = map[string]string{"name": "test"}
	l.tunnels["old"] = tun
	s.tunnels[tun] = struct{}{}
	result := make(chan error, 1)
	go func() {
		_, err := s.restartBinds(l)
		result <- err
	}()
	synctest.Wait()
	return raw, l, tun, result
}

func proxyBeforeReply(t *testing.T, l *leg, id string) net.Conn {
	t.Helper()
	client, peer := net.Pipe()
	t.Cleanup(func() { peer.Close() })
	go l.handleProxy(netx.NewLoggedConn(slog.Default(), client))
	writeProxyHeader(t, peer, id)
	// The handler must look up the ID before the bind RPC returns.
	synctest.Wait()
	return peer
}

func TestProxyBeforeRebindRegistration(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		raw, l, tun, result := pendingReplay(t)
		peer := proxyBeforeReply(t, l, "new")
		raw.reply <- "new"
		require.NoError(t, <-result)
		select {
		case conn := <-tun.accept:
			defer conn.Conn.Close()
			go func() { _, _ = io.WriteString(peer, "ok") }()
			var reply [2]byte
			_, err := io.ReadFull(conn.Conn, reply[:])
			require.NoError(t, err)
			require.Equal(t, "ok", string(reply[:]))
		case <-time.After(time.Second):
			t.Fatal("proxy lost while the new ID was being registered")
		}
	})
}

func TestStalledRebindReleasesLeg(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		raw, l, tun, result := pendingReplay(t)
		peer := proxyBeforeReply(t, l, "old")
		select {
		case err := <-result:
			require.ErrorIs(t, err, context.DeadlineExceeded)
		case <-time.After(time.Minute):
			raw.Close()
			t.Fatal("stalled bind kept the leg locked")
		}
		// Restoring the previous IDs must not route a proxy from the failed bind.
		var buf [1]byte
		_, err := peer.Read(buf[:])
		require.ErrorIs(t, err, io.EOF)
		_, err = l.unbindTunnel(tun)
		require.NoError(t, err)
	})
}
