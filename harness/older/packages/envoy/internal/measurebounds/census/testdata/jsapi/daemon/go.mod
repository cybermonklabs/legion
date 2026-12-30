module github.com/sjawhar/legion/daemon

go 1.24

require (
	github.com/nats-io/nats.go v1.0.0
	github.com/sjawhar/envoy v0.0.0
)

replace (
	github.com/nats-io/nats.go => ../natsgo
	github.com/sjawhar/envoy => ../envoy
)
