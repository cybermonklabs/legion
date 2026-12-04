---
title: Legion daemon state
parent: dispatch-server
depends_on: {contracts: build, envoy-listener: build, dispatch-delivery: build, dispatch-model: build, dispatch-store: build}
paths: [packages/envoy/internal/dispatch/legion]
---
The record in Dispatch of the state that each Legion daemon reports of itself. The Legion board and the Legion delivery metrics read this record, and never a daemon. The intake takes the state events of each daemon from the held durable `legion-state-events`, so that one process at a time applies them. It reads the state of a daemon whole only for the reasons that the `ReadReason` constants name, and no recurring timer reads a daemon. The package also holds the rules of a Legion card, which the board, the metrics and the per-issue facts (`internal/dispatch/legionfacts`) share.
