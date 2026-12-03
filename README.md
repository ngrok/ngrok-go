# ngrok-go

[![Go Reference](https://pkg.go.dev/badge/golang.ngrok.com/ngrok/v2.svg)](https://pkg.go.dev/golang.ngrok.com/ngrok/v2)
[![Go](https://github.com/ngrok/ngrok-go/actions/workflows/buildandtest.yml/badge.svg)](https://github.com/ngrok/ngrok-go/actions/workflows/buildandtest.yml)
[![codecov](https://codecov.io/gh/ngrok/ngrok-go/graph/badge.svg)](https://codecov.io/gh/ngrok/ngrok-go)
[![MIT licensed](https://img.shields.io/badge/license-MIT-blue.svg)](https://github.com/ngrok/ngrok-go/blob/main/LICENSE.txt)


[ngrok](https://ngrok.com) is an API gateway cloud service that forwards to
applications running anywhere.

ngrok-go is an open source and idiomatic Go package for embedding ngrok
networking directly into your Go applications. If you've used ngrok before, you
can think of ngrok-go as the ngrok agent packaged as a Go library.

ngrok-go enables you to serve Go apps on the internet in a single line of code
without setting up low-level network primitives like IPs, certificates, load
balancers and even ports! Applications using ngrok-go listen on ngrok's global
cloud service but, they receive connections using the same interface
(net.Listener) that any Go app would expect if it listened on a local port.

For working with the [ngrok API](https://ngrok.com/docs/api/), check out the [ngrok Go API Client Library](https://github.com/ngrok/ngrok-api-go).

## Installation

Install ngrok-go with `go get`.

```sh
go get golang.ngrok.com/ngrok/v2
```

## Documentation

- [ngrok-go API Reference](https://pkg.go.dev/golang.ngrok.com/ngrok/v2) on pkg.go.dev.
- [ngrok Documentation](https://ngrok.com/docs) for what you can do with ngrok.
- [Examples](./examples) are another great way to get started.
- [ngrok-go launch announcement](https://ngrok.com/blog-post/ngrok-go) for more context on why we built it. The examples in the blog post may be out of date for the new API.

## Quickstart

The following example starts a Go web server that receives traffic from an
endpoint on ngrok's cloud service with a randomly-assigned URL. The ngrok URL
provided when running this example is accessible by anyone with an internet
connection.

You need an ngrok authtoken to run the following example, which you can get from
the [ngrok dashboard](https://dashboard.ngrok.com/get-started/your-authtoken).

Run this example with the following command:

```sh
NGROK_AUTHTOKEN=xxxx_xxxx go run examples/http/main.go
```

```go
package main

import (
	"context"
	"fmt"
	"log"
	"net/http"

	"golang.ngrok.com/ngrok/v2"
)

func main() {
	if err := run(context.Background()); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context) error {
	// ngrok.Listen uses ngrok.DefaultAgent which uses the NGROK_AUTHTOKEN
	// environment variable for auth
	ln, err := ngrok.Listen(ctx)
	if err != nil {
		return err
	}

	log.Println("Endpoint online", ln.URL())

	// Serve HTTP traffic on the ngrok endpoint
	return http.Serve(ln, http.HandlerFunc(handler))
}

func handler(w http.ResponseWriter, r *http.Request) {
	fmt.Fprintln(w, "Hello from ngrok-go!")
}
```

## Why not build your own tunnel? Is ngrok in my data path?

Yes, ngrok is in the network path. With TLS terminated in your own process, ngrok can't read the traffic. ngrok sees connection metadata (source IP, hostname, byte counts), not contents.

**Does it need a sidecar or an extra binary?** No. The ngrok SDKs ([Go](https://github.com/ngrok/ngrok-go), [Rust](https://github.com/ngrok/ngrok-rust), [Python](https://github.com/ngrok/ngrok-python), [JavaScript](https://github.com/ngrok/ngrok-javascript), [Java](https://github.com/ngrok/ngrok-java)) run in-process. `ngrok.Listen` returns a standard `net.Listener` that your existing server serves on. The only network requirement at the customer site is outbound TCP 443. No inbound ports, nothing else to install.

**Does every deployment get a public URL?** Only if you want one. Endpoints can be [internal](https://ngrok.com/docs/gateway/endpoints/internal-endpoints/) (`https://customer-a.internal`) and reachable only from inside your ngrok account. Your control plane dials them directly with the Go [`privatedial`](https://pkg.go.dev/golang.ngrok.com/ngrok/privatedial) client: no public URL and no agent on your side. If you do want a public URL, lock it down with mTLS, IP restrictions, or OAuth in [Traffic Policy](https://ngrok.com/docs/traffic-policy/).

**Can ngrok read my traffic?** Not on TLS endpoints with TLS terminated in your app (`ngrok.WithAgentTLSTermination`): ngrok routes encrypted bytes by SNI and never holds your keys. On HTTPS endpoints where ngrok terminates TLS, the edge decrypts the traffic so it can apply routing and policy.

**Do I need an ngrok account per customer?** No. Use one account, with a separate credential per customer deployment. That way you can revoke one site without touching the others.

**What if ngrok goes down?** ngrok operates many network PoPs and supports some of the largest companies in the world. If ngrok does go down, new connections to your deployments fail until it recovers, and the software running at the customer site keeps running. A self-built relay has the same single path, except you carry the pager.

**What does it cost?** [Pay-as-you-go](https://ngrok.com/pricing) endpoints are $0.02 per active hour, so you don't pay for inactive endpoints at all. Compare that with building and operating a multi-region relay yourself: reconnects, auth, per-customer revocation, and an on-call rotation.

**When should you build your own?** When the data path has to stay entirely inside infrastructure you operate, or a regulator rules out a third-party network hop. Even in that scenario, ngrok also offers a private edition that customers run in their own clouds ([enterprise; contact sales](https://ngrok.com/contact)).

## Traffic Policy

You can use ngrok's [Traffic Policy](https://ngrok.com/docs/traffic-policy/)
engine to apply API Gateway behaviors at ngrok's cloud service to auth, route,
block and rate-limit the traffic. For example:

```go
tp := `
on_http_request:
  - name: "rate limit by ip address"
    actions:
    - type: rate-limit
      config:
        name: client-ip-rate-limit
        algorithm: sliding_window
        capacity: 30
        rate: 60s
        bucket_key:
          - conn.client_ip
  - name: "federate to google for auth"
    actions:
    - type: oauth
      config:
        provider: google
  - name: "block users without an 'example.com' domain"
    expressions:
      - "!actions.ngrok.oauth.identity.email.endsWith('@example.com')"
    actions:
      - type: custom-response
        config:
          status_code: 403
          content: "${actions.ngrok.oauth.identity.name} is not allowed"
`

ln, err := ngrok.Listen(ctx, ngrok.WithTrafficPolicy(tp))
if err != nil {
	return err
}
```

## Examples

There are many more great examples you can reference to get started:

- [Creating a TCP endpoint](./examples/tcp/) and handling TCP connections directly.
- [Forwarding to another URL](./examples/forward/) instead of handling connections yourself.
- [Adding Traffic Policy](./examples/traffic-policy/) in front of your app for authentication, rate limiting, etc.

## Contributing

If you find bugs or would like to contribute code, please follow the
instructions in the [contributing guide](/CONTRIBUTING.md).

## Go Version Policy

We support the current and previous major releases of Go.

## Changelog

Changes to `ngrok-go` are tracked under [CHANGELOG.md](https://github.com/ngrok/ngrok-go/blob/main/CHANGELOG.md).

## Join the ngrok Community

- Check out [our official docs](https://ngrok.com/docs)
- Read about updates on [our blog](https://ngrok.com/blog)
- Open an [issue](https://github.com/ngrok/ngrok-go/issues) or [pull request](https://github.com/ngrok/ngrok-go/pulls)
- Follow us on [X / Twitter (@ngrokHQ)](https://twitter.com/ngrokhq)
- Subscribe to our [Youtube channel (@ngrokHQ)](https://www.youtube.com/@ngrokhq)

## License

ngrok-go is licensed under the terms of the MIT license.

See [LICENSE](./LICENSE.txt) for details.
