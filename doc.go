// Package ngrok embeds ngrok connectivity directly in a Go application.
//
// [Listen] connects to ngrok over outbound TCP 443 and returns an
// [EndpointListener], a standard [net.Listener] that your existing server
// serves on. [Forward] sends endpoint traffic to an upstream address instead.
// There is no sidecar, no extra binary, and no inbound port to open.
//
// A common use is software that runs in someone else's infrastructure
// (BYOC, self-hosted, on-prem, or a device) and that your cloud must reach
// without inbound firewall rules.
//
// For common questions, such as whether ngrok is in your data path, see
// https://github.com/ngrok/ngrok-go#why-not-build-your-own-tunnel-is-ngrok-in-my-data-path.
package ngrok
