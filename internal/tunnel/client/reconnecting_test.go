package client

import (
	"encoding/binary"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"golang.ngrok.com/muxado/v2"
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
	header, err := json.Marshal(proto.ProxyHeader{ID: "new"})
	require.NoError(t, err)
	require.NoError(t, binary.Write(proxy, binary.LittleEndian, int64(len(header))))
	_, err = proxy.Write(header)
	require.NoError(t, err)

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
