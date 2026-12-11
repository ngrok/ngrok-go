package config

import (
	"testing"

	"golang.ngrok.com/ngrok/v2/internal/tunnel/proto"
)

func TestScheme(t *testing.T) {
	cases := testCases[*httpOptions, proto.HTTPEndpoint]{
		{
			name:        "default",
			opts:        HTTPEndpoint(),
			expectProto: new(string(SchemeHTTPS)),
		},
		{
			name:        "set https",
			opts:        HTTPEndpoint(WithScheme(SchemeHTTPS)),
			expectProto: new(string(SchemeHTTPS)),
		},
		{
			name:        "force http",
			opts:        HTTPEndpoint(WithScheme(SchemeHTTP)),
			expectProto: new(string(SchemeHTTP)),
		},
	}

	cases.runAll(t)
}
