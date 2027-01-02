---
title: Dispatch deploys and delivery
parent: dispatch-server
depends_on:
  clock: build
  dispatch-api: build
  dispatch-architecture: build
  dispatch-asks: build
  dispatch-github: build
  dispatch-issues: build
  dispatch-lib: build
  dispatch-model: build
  dispatch-platform: build
  dispatch-store: build
  envoy: build
  envoy-ci-evidence: build
  envoy-eventline: build
  envoy-listener: build
paths:
  - packages/envoy/dispatchops/deploys
  - packages/envoy/internal/dispatch/deliveryaudit
  - packages/envoy/internal/dispatch/api/apicode/deploys_codes.go
  - packages/envoy/internal/dispatch/api/apicode/deploys_conditions.go
  - packages/envoy/internal/cistore/reader.go
  - packages/envoy/internal/cistore/reader_test.go
  - packages/envoy/internal/dispatch/api/delivery/deps_deploys.go
  - packages/envoy/internal/dispatch/api/core/deps_deploys.go
  - packages/envoy/internal/dispatch/api/apitest/testserver/testserver_deploys.go
  - packages/envoy/cmd/dispatch/boot_config_deploys.go
  - packages/envoy/cmd/dispatch/settings_deploys.go
  - packages/envoy/cmd/dispatch/settings_deploys_test.go
  - packages/envoy/internal/dispatch/api/apitest/routedrives/module_deploys.go
  - packages/envoy/internal/dispatch/api/testdata/issue_key_census/deploys.txt
  - packages/envoy/internal/dispatch/api/tests/sight/module_deploys_test.go
  - packages/envoy/internal/dispatch/api/tests/routes/module_deploys_test.go
---
