module github.com/sjawhar/legion/atefake

go 1.27.3

require (
	go.ate.dev/substrate v0.0.0
	google.golang.org/grpc v1.85.0
	google.golang.org/protobuf v1.36.12
)

require (
	golang.org/x/net v0.65.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
	golang.org/x/text v0.45.0 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20261110000943-09e21b237f2c // indirect
)

replace go.ate.dev/substrate => github.com/sjawhar/substrate v0.0.0-20261222091443-ef10c1dfc027
