module github.com/sjawhar/envoy/internal/dispatch

go 1.27.5

// packages/envoy/go.mod says why these modules have a replacement. A replacement acts only in a
// main module, so a build of this one with GOWORK=off reads them here.
replace github.com/reearth/ygo => github.com/cybermonklabs/ygo v1.55.1-legion.43

replace github.com/gorilla/websocket => github.com/gorilla/websocket v1.5.4-0.20240701034025-d67f41855da4

replace github.com/nats-io/nats-server/v2 => github.com/sjawhar/nats-server/v2 v2.0.0-20261221025907-9e6ca93e0c1f

replace github.com/sjawhar/envoy => ../../packages/envoy
