---
title: Dispatch checks and results
parent: dispatch-server
depends_on: {dispatch-issues: build, dispatch-github: build, dispatch-legion: build, dispatch-lib: build, dispatch-platform: build, dispatch-store: build, envoy-listener: build, envoy-ci-evidence: build, daemon: runtime, pi-legion: runtime, dispatch-documents: build, envoy-eventline: build}
paths:
  - packages/envoy/internal/dispatch/checkapply
  - packages/envoy/internal/dispatch/evals
  - packages/envoy/internal/dispatch/specresults
  - packages/envoy/internal/dispatch/model/checks_model.go
  - packages/envoy/internal/dispatch/api/apicode/checks_codes.go
  - packages/envoy/internal/dispatch/api/apicode/checks_conditions.go
  - packages/envoy/dispatchwire/checks
  - packages/envoy/dispatchwire/events/checks.go
  - packages/envoy/internal/dispatch/api/deps_checks.go
  - packages/envoy/internal/dispatch/api/server_results_state.go
  - packages/envoy/internal/dispatch/api/testserver_checks_test.go
---
