---
title: Dispatch checks and results
parent: dispatch-server
depends_on:
  clock: build
  contracts: build
  daemon: runtime
  dispatch-delivery: build
  dispatch-docs: build
  dispatch-documents: build
  dispatch-duty: build
  dispatch-github: build
  dispatch-issues: build
  dispatch-legion: build
  dispatch-lib: build
  dispatch-model: build
  dispatch-platform: build
  dispatch-pmdoc: build
  dispatch-refs: build
  dispatch-store: build
  envoy: build
  envoy-ci-evidence: build
  envoy-eventline: build
  envoy-listener: build
  pi-legion: runtime
paths:
  - packages/envoy/internal/dispatch/checkapply
  - packages/envoy/internal/dispatch/evals
  - packages/envoy/internal/dispatch/specresults
  - packages/envoy/internal/dispatch/model/checks_model.go
  - packages/envoy/internal/dispatch/api/apicode/checks_codes.go
  - packages/envoy/internal/dispatch/api/apicode/checks_conditions.go
  - packages/envoy/internal/dispatch/api/deps_checks.go
  - packages/envoy/internal/dispatch/api/core/deps_checks.go
  - packages/envoy/internal/dispatch/api/server_results_state.go
  - packages/envoy/internal/dispatch/api/core/server_results_state.go
  - packages/envoy/internal/dispatch/api/apitest/testserver/testserver_checks.go
---
