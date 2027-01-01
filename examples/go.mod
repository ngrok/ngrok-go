module golang.ngrok.com/ngrok/examples

go 1.26.0

require (
	github.com/valyala/fasthttp v1.85.0
	golang.ngrok.com/ngrok/v2 v2.0.0
)

require (
	github.com/jpillora/backoff v1.1.0 // indirect
	github.com/klauspost/compress v1.21.0 // indirect
	github.com/molecule-man/go-brrr v1.3.2-0.20261101111244-7f3bd1ff320b // indirect
	github.com/valyala/bytebufferpool v1.0.0 // indirect
	go.uber.org/multierr v1.11.0 // indirect
	golang.ngrok.com/muxado/v2 v2.1.0 // indirect
	golang.org/x/net v0.65.0 // indirect
	google.golang.org/protobuf v1.36.12 // indirect
)

replace (
	golang.ngrok.com/ngrok/v2 => ../
	golang.ngrok.com/ngrok/v2/rpc => ../rpc
)
