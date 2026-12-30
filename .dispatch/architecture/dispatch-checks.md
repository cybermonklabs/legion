---
title: Dispatch checks and results
parent: dispatch-server
depends_on:
  clock: build
  contracts: build
  daemon: runtime
  dispatch-api: build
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
  - packages/envoy/internal/dispatch/cireconcile
  - packages/envoy/internal/dispatch/evals
  - packages/envoy/internal/dispatch/specresults
  - packages/envoy/internal/dispatch/model/checks_model.go
  - packages/envoy/internal/dispatch/api/apicode/checks_codes.go
  - packages/envoy/internal/dispatch/api/apicode/checks_conditions.go
  - packages/envoy/internal/cistore/read_watch.go
  - packages/envoy/internal/cistore/read_watch_test.go
  - packages/envoy/internal/cistore/verify_watch.go
  - packages/envoy/internal/cistore/verify_watch_test.go
  - packages/envoy/internal/cistore/verify_watch_listing_test.go
  - packages/envoy/internal/cistore/verify_watch_stall_test.go
  - packages/envoy/internal/cistore/verify_window_test.go
  - packages/envoy/internal/cistore/marks.go
  - packages/envoy/internal/cistore/marks_test.go
  - packages/envoy/internal/dispatch/api/deps_checks.go
  - packages/envoy/internal/dispatch/api/core/deps_checks.go
  - packages/envoy/internal/dispatch/api/server_results_state.go
  - packages/envoy/internal/dispatch/api/core/server_results_state.go
  - packages/envoy/internal/dispatch/api/apitest/testserver/testserver_checks.go
  - packages/envoy/internal/dispatch/api/apitest/testserver/module_checks.go
  - packages/envoy/internal/dispatch/api/testdata/issue_key_census/checks.txt
  - packages/envoy/internal/dispatch/api/tests/access/module_checks_test.go
  - packages/envoy/internal/dispatch/api/tests/documents/module_checks_test.go
  - packages/envoy/internal/dispatch/api/tests/issues/module_checks_test.go
  - packages/envoy/internal/dispatch/api/tests/legion/module_checks_test.go
  - packages/envoy/internal/dispatch/api/tests/routes/module_checks_test.go
---
