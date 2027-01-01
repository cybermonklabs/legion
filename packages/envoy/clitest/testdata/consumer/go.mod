module example.com/clitestconsumer

go 1.27.5

require github.com/sjawhar/envoy v0.0.0

replace github.com/sjawhar/envoy => ../../..

replace github.com/reearth/ygo => github.com/cybermonklabs/ygo v1.55.1-legion.37.1

replace github.com/gorilla/websocket => github.com/gorilla/websocket v1.5.4-0.20240701034025-d67f41855da4

replace github.com/nats-io/nats-server/v2 => github.com/sjawhar/nats-server/v2 v2.0.0-20261221025907-9e6ca93e0c1f
