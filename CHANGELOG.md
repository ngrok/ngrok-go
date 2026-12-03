## 1.14.0

v1.13.0 is retracted. It was published by mistake in January 2025 from an older commit than v1.12.1. It renames `WithBindings` to `WithBinding` and reports its version as 1.9.1. The Go tool no longer picks v1.13.0 for `@latest` or `go get -u`, and an explicit `go get golang.ngrok.com/ngrok@v1.13.0` prints a retraction warning.

Migrating from v1.13.0: change calls to `config.WithBinding("x")` to `config.WithBindings("x")`. No other code changes are needed.

Enhancements:

- Adds the optional `AgentMetricsSession` interface, which the `Session` from `Connect` implements. `AgentMetricsSettings` returns the agent metrics settings that the ngrok service sends for the current connection, and `SendAgentMetrics` sends one encoded metrics batch on a new stream of that connection. Backported from ngrok-go v2 (#275).
- Adds the optional `TunnelIDer` interface, which the `Tunnel` and `Forwarder` values of this package implement. `TunnelID` returns the tunnel resource ID (`tn_...`) from the bind response, or `""` when the service does not send it. Backported from ngrok-go v2 (#238).

Both are separate interfaces, so code that implements `Session`, `Tunnel` or `Forwarder` still compiles.

## 1.12.1

Fixes:

- Fix reported version of the ngrok-go sdk.

## 1.12.0

Breaking changes:

- Renames pre-release option `WithAllowsPooling` to `WithPoolingEnabled`
- 

## 1.11.0

Enhancements:

- Adds `WithAllowsPooling` option, allowing the endpoint to pool with other endpoints with the same host/port/binding
- Adds `WithURL` option, specifying a URL for the endpoint
- Adds `WithTrafficPolicy` option, applying Traffic Policy to the endpoint

Changes:

- Deprecates `WithPolicyString` in favor of `WithTrafficPolicy`

## 1.10.0

Enhancements:

- Adds fasthttp example
- Adds `WithBindings` option
- Adds support for `TrafficPolicy` field
 
Changes:

- Replace log adapter module license symlinks with full files
- Send `Policy` to the backend as a `TrafficPolicy` string
- unsafe.Pointer -> atomic.Pointer

Bug fixes:

- Propagate half-closes correctly in forward

## 1.9.1

Bug fixes:

- Protect against writing to closed channel on shutdown

## 1.9.0
Enhancements:

- Adds `WithAdditionalServers` and `WithMultiLeg` options

## 1.8.1
Enhancements:

- Provides access to structs for building a Traffic Policy configuration

Breaking changes:

- Renames pre-release option `WithPolicyConfig` to `WithPolicyString`
- Changes signature of `WithPolicy` option to accept the newly exposed structs for building a Traffic Policy configuration

## 1.8.0
- Adds the `WithPolicy` and `WithPolicyConfig` options for applying a Traffic Policy to an endpoint.

## 1.7.0

- Adds the `WithAppProtocol` option for labeled listeners and HTTP endpoints.

  This provides a protocol hint that can be used to enable support for HTTP/2 to
  the backend service.

## 1.6.0

- Adds support for remote stop of listener.

## 1.5.1

- Adds TLS Renegotiation to the backend `tls.Config`.

## 1.5.0

- Added new forwarding API. See `[Session].ListenAndForward` and `[Session].ListenAndServeHTTP`.
- Deprecates `WithHTTPServer` and `WithHTTPHandler`. Use `[Session].ListenAndServeHTTP` instead.

## 1.4.0

- Switch to `connect.ngrok-agent.com:443` as the default server address
- Add nicer error types that expose the ngrok error code

## 1.0.0 (2023-01-10)

Enhancements:

- Initial release
