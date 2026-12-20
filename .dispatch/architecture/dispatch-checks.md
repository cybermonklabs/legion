---
title: Dispatch checks and results
parent: dispatch-server
depends_on: [dispatch-issues, dispatch-github, dispatch-legion, dispatch-lib, dispatch-platform, envoy-listener, envoy-ci-evidence, daemon, pi-legion]
paths:
  - packages/envoy/internal/dispatch/cireconcile
  - packages/envoy/internal/dispatch/evals
  - packages/envoy/internal/dispatch/specresults
  - packages/envoy/internal/dispatch/model/checks_model.go
  - packages/envoy/internal/cistore/verify_watch.go
  - packages/envoy/internal/cistore/verify_watch_test.go
  - packages/envoy/internal/cistore/verify_watch_listing_test.go
  - packages/envoy/internal/cistore/verify_watch_stall_test.go
  - packages/envoy/internal/cistore/marks.go
  - packages/envoy/internal/cistore/marks_test.go
  - packages/envoy/dispatchwire/checks
  - packages/envoy/dispatchwire/events/checks.go
  - packages/envoy/internal/dispatch/api/deps_checks.go
  - packages/envoy/internal/dispatch/api/server_results_state.go
  - packages/envoy/internal/dispatch/api/testserver_checks_test.go
  - packages/envoy/cmd/dispatch/boot_config_checks.go
  - packages/envoy/cmd/dispatch/settings_checks.go
  - packages/envoy/cmd/dispatch/settings_checks_test.go
---
