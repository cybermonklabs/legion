---
title: Dispatch deploys and delivery
parent: dispatch-server
depends_on: {contracts: build, clock: build, dispatch-architecture: build, dispatch-asks: build, dispatch-issues: build, dispatch-github: build, dispatch-lib: build, dispatch-platform: build, dispatch-store: build, envoy-ci-evidence: build, envoy-listener: build}
paths:
  - packages/envoy/internal/dispatch/deliveryaudit
  - packages/envoy/internal/dispatch/api/apicode/deploys_codes.go
  - packages/envoy/internal/dispatch/api/apicode/deploys_conditions.go
  - packages/envoy/internal/cistore/reader.go
  - packages/envoy/internal/cistore/reader_test.go
  - packages/envoy/dispatchwire/deploys
  - packages/envoy/dispatchwire/events/deploys.go
---
