module static-scraper-plugin

go 1.27.3

require (
	github.com/PuerkitoBio/goquery v1.14.0
	github.com/hashicorp/go-plugin v1.6.3
	github.com/metruzanca/nanoflux/pluginapi v0.0.0
)

require (
	github.com/andybalholm/cascadia v1.3.5 // indirect
	github.com/fatih/color v1.7.0 // indirect
	github.com/golang/protobuf v1.5.4 // indirect
	github.com/hashicorp/go-hclog v0.14.1 // indirect
	github.com/hashicorp/yamux v0.1.1 // indirect
	github.com/mattn/go-colorable v0.1.4 // indirect
	github.com/mattn/go-isatty v0.0.17 // indirect
	github.com/oklog/run v1.0.0 // indirect
	golang.org/x/net v0.62.0 // indirect
	golang.org/x/sys v0.49.0 // indirect
	golang.org/x/text v0.43.0 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20260526163538-3dc84a4a5aaa // indirect
	google.golang.org/grpc v1.83.2 // indirect
	google.golang.org/protobuf v1.36.11 // indirect
)

replace github.com/metruzanca/nanoflux/pluginapi => ../../pluginapi
