package ngrok

import (
	"bufio"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"golang.ngrok.com/ngrok/v2/internal/testutil/ngroktest"
)

func TestUpstreamAddressFormats(t *testing.T) {
	for addr, want := range map[string]string{
		"80":                    "http://localhost:80",
		"8080":                  "http://localhost:8080",
		"localhost:8080":        "http://localhost:8080",
		"example.com:8080":      "http://example.com:8080",
		"127.0.0.1:8080":        "http://127.0.0.1:8080",
		"[::1]:8080":            "http://[::1]:8080",
		"example.com":           "http://example.com",
		"http://example.com":    "http://example.com",
		"https://example.com":   "https://example.com",
		"tcp://localhost:22":    "tcp://localhost:22",
		"file:///srv/www":       "file:///srv/www",
		"/var/run/service.sock": "/var/run/service.sock",
		"":                      "",
	} {
		target, err := WithUpstream(addr).target()
		require.NoError(t, err, addr)
		assert.Equal(t, want, target.url.String(), addr)
	}
}

func TestForwardToPortAndHostAddresses(t *testing.T) {
	upstream, err := url.Parse(bodyServer(t, "from upstream"))
	require.NoError(t, err)
	a, sess := connectAgent(t, ngroktest.NewServer(t))

	for _, endpointURL := range []string{"https://app.ngrok.test", "tcp://1.tcp.ngrok.test:1234"} {
		for _, addr := range []string{upstream.Port(), upstream.Host, "localhost:" + upstream.Port()} {
			f, err := a.Forward(t.Context(), WithUpstream(addr), WithURL(endpointURL))
			require.NoError(t, err)

			client := sess.DialEndpoint(f.ID(), testClientAddr)
			body, err := (&edgeConn{conn: client, r: bufio.NewReader(client)}).get()
			require.NoError(t, err, "%s to %s", endpointURL, addr)
			assert.Equal(t, "from upstream", body, "%s to %s", endpointURL, addr)
			require.NoError(t, client.Close())
			require.NoError(t, f.Close())
		}
	}
}
