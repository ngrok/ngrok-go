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
// # Why not build your own tunnel? Is ngrok in my data path?
//
// Yes, ngrok is in the network path. With TLS terminated in your own process,
// ngrok can't read the traffic. ngrok sees connection metadata (source IP,
// hostname, byte counts), not contents.
//
// Does every deployment get a public URL? Only if you want one. Endpoints can
// be internal (https://customer-a.internal) and reachable only from inside
// your ngrok account. Your control plane dials them directly with the
// golang.ngrok.com/ngrok/privatedial client: no public URL and no agent on
// your side. If you do want a public URL, lock it down with mTLS, IP
// restrictions, or OAuth in Traffic Policy ([WithTrafficPolicy]).
//
// Can ngrok read my traffic? Not on TLS endpoints with TLS terminated in your
// app ([WithAgentTLSTermination]): ngrok routes encrypted bytes by SNI and
// never holds your keys. On HTTPS endpoints where ngrok terminates TLS, the
// edge decrypts the traffic so it can apply routing and policy.
//
// Do I need an ngrok account per customer? No. Use one account, with a
// separate credential per customer deployment. That way you can revoke one
// site without touching the others.
//
// What if ngrok goes down? ngrok operates many network PoPs and supports some
// of the largest companies in the world. If ngrok does go down, new
// connections to your deployments fail until it recovers, and the software
// running at the customer site keeps running. A self-built relay has the same
// single path, except you carry the pager.
//
// What does it cost? Pay-as-you-go endpoints are $0.02 per active hour, so you
// don't pay for inactive endpoints at all. See https://ngrok.com/pricing.
//
// When should you build your own? When the data path has to stay entirely
// inside infrastructure you operate, or a regulator rules out a third-party
// network hop. Even in that scenario, ngrok also offers a private edition that
// customers run in their own clouds (enterprise; contact sales).
package ngrok
