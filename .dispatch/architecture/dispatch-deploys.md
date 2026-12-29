---
title: Dispatch deploys and delivery
parent: dispatch-server
depends_on: {dispatch-architecture: build, dispatch-asks: build, dispatch-issues: build, dispatch-github: build, dispatch-lib: build, dispatch-platform: build, envoy-listener: build, clock: build, dispatch-store: build, envoy: build, envoy-ci-evidence: build, envoy-eventline: build}
paths:
  - packages/envoy/internal/dispatch/deliveryaudit
  - packages/envoy/internal/dispatch/api/apicode/deploys_codes.go
  - packages/envoy/internal/dispatch/api/apicode/deploys_conditions.go
  - packages/envoy/internal/cistore/reader.go
  - packages/envoy/internal/cistore/reader_test.go
  - packages/envoy/internal/dispatch/api/deps_deploys.go
  - packages/envoy/internal/dispatch/api/core/deps_deploys.go
  - packages/envoy/internal/dispatch/api/apitest/testserver/testserver_deploys.go
  - packages/envoy/internal/dispatch/api/apitest/testserver/module_deploys.go
  - packages/envoy/internal/dispatch/api/tests/routes/module_deploys_test.go
---
