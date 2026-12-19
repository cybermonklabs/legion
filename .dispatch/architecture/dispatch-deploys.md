---
title: Dispatch deploys and delivery
parent: dispatch-server
depends_on: [dispatch-asks, dispatch-issues, dispatch-github, dispatch-lib, dispatch-platform, envoy-listener, dispatch-store, clock, envoy-ci-evidence]
paths:
  - packages/envoy/internal/dispatch/deliveryaudit
  - packages/envoy/internal/cistore/reader.go
  - packages/envoy/internal/cistore/reader_test.go
  - packages/envoy/dispatchwire/deploys
  - packages/envoy/dispatchwire/events/deploys.go
---
