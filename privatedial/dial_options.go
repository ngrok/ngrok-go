package privatedial

import "maps"

// DialOption is a functional option for DialContextWithOptions.
type DialOption func(*dialOpts)

type dialOpts struct {
	metadata map[string]string
}

// WithMetadata sends md to the server with the dial, to describe the
// connection that the caller forwards.
//
// The server reserves keys that start with "ngrok.". The server does not
// verify the values. Any credential that can dial in the account can set
// any key, so do not use the values as an authentication signal.
func WithMetadata(md map[string]string) DialOption {
	// Copy the map so that later changes by the caller do not race with
	// the marshal of the dial request.
	md = maps.Clone(md)
	return func(o *dialOpts) {
		o.metadata = md
	}
}
