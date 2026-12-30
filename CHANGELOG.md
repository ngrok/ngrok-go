## 2.7.0

This release requires Go 1.26 or later. Releases 2.1.2 through 2.6.0 required
Go 1.25.7.

Changes:

- `Forward` and `SetUpstream` return an error when `WithUpstreamProtocol`
  names a protocol other than `""`, `http1` or `http2` (case-insensitive).
  Earlier releases treated any other value as `http1`.
- With `WithUpstreamProtocol("http2")`, the ngrok service sends HTTP/2 to the
  agent for `http://` and `https://` upstreams again, as in 2.1.1, and rejects
  WebSocket upgrades (ERR_NGROK_3004). Leave the protocol unset for upstreams
  that serve WebSockets.

Fixes:

- Upgrade muxado-go from v2.0.1 to v2.1.0:
  - Stop the heartbeat monitor from hanging, and leaking its goroutine, when
    a heartbeat response arrives just after a heartbeat timeout
  - Close a stream that opens while the session is closing, instead of
    leaking it
  - Fix a GOAWAY frame length bug that could make the next frame be read
    wrongly
- Keep answering server heartbeats while the agent restores its tunnels after
  a reconnect. An agent with many endpoints could miss the heartbeat deadline,
  get disconnected and start over in a loop.
- Forward h2c to `http://` upstreams set with `WithUpstreamProtocol("http2")`
  again, which gRPC servers need. Since 2.1.2 the forwarder sent HTTP/1.1 and
  the client got a 502.
- Keep the agent connected when one leg of a multi-leg session
  (`WithMultiLeg`) goes down, and bind tunnels once one leg is up instead of
  waiting for all of them. Fix a race on server addresses when legs connect at
  the same time.
- Report the final status code in `EventHTTPRequestComplete` when the upstream
  first sends an informational response such as `103 Early Hints`
- `Agent.Endpoints` lists each forwarder once, and no longer after `Close`.
  Earlier releases also listed the forwarder's internal listener, so code that
  counts endpoints after `Forward` sees one entry instead of two.
- With `WithProxyURL`, connect through the proxy only once on later `Connect`
  and `Diagnose` calls. Earlier releases asked the proxy to connect to itself
  first, which fails on proxies that don't allow it.
- Report the SDK's own version to the ngrok service. Releases 2.1.2 through
  2.6.0 reported 2.1.1.
- Fix a data race on the session's logger and client ID during reconnects

## 2.6.0

Enhancements:

- Adds `WithAgentID` and `WithAgentIDFunc`, which send an agent ID to the
  ngrok service on each connect and reconnect

Fixes:

- Fix a race on the leg number when legs of a multi-leg session reconnect at
  the same time

## 2.5.0

Enhancements:

- Adds `UpstreamSetter`, reached by type assertion on an `EndpointForwarder`,
  which replaces the upstream URL, dialer and TLS client config of a running
  forwarder together. Adds `Upstream.Addr` and `Upstream.Dialer`.

Fixes:

- Update `EndpointForwarder.UpdatedAt` when the forwarder is updated
- Fix a data race between updating an endpoint and reading its fields
- Check the upstream address in `Forward` before opening the endpoint, instead
  of leaving the endpoint open when the address is invalid

## 2.4.0

Enhancements:

- Adds `EventUpstreamDialComplete` and `EventUpstreamTLSHandshakeComplete`,
  reporting the duration and error of each upstream dial and TLS handshake

## 2.3.0

Enhancements:

- Adds `AgentSessionMetrics`, reached by type assertion on an `AgentSession`,
  which sends agent metrics batches over the existing session, with
  `MetricsSettings` and `ErrMetricsUnsupported`
- `Connect` logs a warning when the binary was built with a Go version that
  still trusts the compromised eMudhra intermediate CAs (older than 1.26.10,
  or 1.27.0 through 1.27.2)

Fixes:

- Keep the `Forwarded` and `X-Forwarded-*` headers on requests to HTTP
  upstreams. Since 2.1.2 they were removed, which broke https detection,
  secure cookies and client IP reporting in upstream apps.

## 2.2.1

Fixes:

- Redact authtokens, session cookies and bind tokens from RPC debug logs.
  Structured log handlers such as `slog.JSONHandler` previously wrote these
  credentials verbatim.
- Forward raw bytes for `tcp` and `tls` endpoints whose upstream URL has an
  `http` or `https` scheme, instead of parsing the traffic as HTTP, which
  stalled the connection. This regressed in 2.1.2.
- Time out HTTP requests whose headers never complete
- Don't panic when `Accept` fails before the agent first connects

## 2.2.0

Enhancements:

- Adds `UpdateableEndpointForwarder`, reached by type assertion on an
  `EndpointForwarder`, to change the upstream URL and to patch an endpoint's
  name, description, metadata, pooling and Traffic Policy while it is running
- Adds `AgentSessionDetails`, reached by type assertion on an `AgentSession`,
  exposing the account name, plan name, region and banner of the session

Fixes:

- Close the upstream HTTP transport when each forwarded connection finishes,
  instead of leaking an upstream socket and its goroutines per connection
- Stop leaking a goroutine for each forwarded HTTP connection

## 2.1.4

Enhancements:

- `DiagnoseResult` now includes `PeerCertificates`, the certificate chain the
  server presented during the TLS handshake

## 2.1.3

Enhancements:

- Adds `CreatedAt`, `UpdatedAt`, `TunnelSessionID` and `TunnelID` to `Endpoint`

## 2.1.2

Enhancements:

- Adds `WithName` option and `Endpoint.Name`, setting a name for the endpoint
- Adds `Endpoint.Wait`, blocking until the endpoint stops
- Adds `AgentSession.ID`, returning the server-assigned agent session ID
- Adds `Diagnoser`, reached by type assertion on an `Agent`, which probes
  connectivity to the ngrok service over TCP, TLS and muxado. Use
  `IsTCPDiagnoseFailure`, `IsTLSDiagnoseFailure` and `IsMuxadoDiagnoseFailure`
  to tell which step failed.
- Adds `ConnectionOpened`, `ConnectionClosed` and `HTTPRequestComplete` events,
  reporting per-connection byte counts and durations and per-request status
  codes. Forwarders now proxy `http` and `https` upstreams as HTTP rather than
  copying raw bytes.

## 2.1.1

Fixes:

- Don't close connections twice after join completes
- Fixed a race condition by passing agentSession directly to event emitters instead of locked field

## 2.1.0

Fixes:

- fixed outdated readme content/links
- updated traffic policy example

Enhancements:

- Remove all remaining log15 references, use slog.Logger everywhere

## 2.0.0

This is a breaking-change release that updates ngrok-go to a new, simplified
API.

Enhancements:
- Dramatically simplified the API to remove many overlapping options, options
  that are now deprecated, unnecessary convenience functions, and more.
- Simplified the API by removing all protocol-specific behaviors (which have
  all been moved to Traffic Policy).
- Removed the config package. All of its options are now folded into the
  top-level package or removed because they were migrated into Traffic Policy.
- Updates the API to use new ngrok terminology of Agents, Endpoints Upstreams,
  and Traffic Policy.
- Removes functionality that is now deprecated (like labeled tunnels).
- Added support for agent-based TLS termination and Mutual TLS termination.
- Added support for full TLS control over forwarding to the upstream.
- Added support for full control over dialing the upstream.
- Removed a bespoke logging interface in favor of `log/slog`.
- Removed the prototype policy package that was not well supported.
- Separated out a concept of an Agent from its Session which were previously
  co-mingled.
- Added integration tests.

## 1.12.1

Fixes:

- Fix reported version of the ngrok-go sdk.

## 1.12.0

Breaking changes:

- Renames pre-release option `WithAllowsPooling` to `WithPoolingEnabled`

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
