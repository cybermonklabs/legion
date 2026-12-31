---
title: Dispatch asks
parent: dispatch-server
depends_on:
  clock: build
  contracts: build
  dispatch-api: build
  dispatch-asks-rows: build
  dispatch-events: build
  dispatch-graph: build
  dispatch-issues: build
  dispatch-lib: build
  dispatch-model: build
  dispatch-platform: build
  dispatch-pmdoc: build
  dispatch-projects: build
  dispatch-refs: build
  dispatch-store: build
  dispatch-text: build
paths:
  - packages/envoy/internal/dispatch/asks
  - packages/envoy/internal/dispatch/answerswindow
  - packages/envoy/internal/dispatch/model/asks_model.go
  - packages/envoy/internal/dispatch/api/apicode/asks_codes.go
  - packages/envoy/internal/dispatch/api/apicode/asks_conditions.go
  - packages/envoy/internal/dispatch/api/apitest/testserver_asks.go
  - packages/envoy/internal/dispatch/api/apitest/testserver/testserver_asks.go
---
