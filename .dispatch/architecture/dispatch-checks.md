---
title: Dispatch checks and results
parent: dispatch-server
depends_on: [contracts, clock, dispatch-issues, dispatch-delivery, dispatch-duty, dispatch-github, dispatch-legion, dispatch-lib, dispatch-model, dispatch-platform, dispatch-pmdoc, dispatch-refs, dispatch-store, envoy, envoy-listener, envoy-ci-evidence, daemon, pi-legion]
paths:
  - packages/envoy/internal/dispatch/cireconcile
  - packages/envoy/internal/dispatch/evals
  - packages/envoy/internal/dispatch/specresults
  - packages/envoy/internal/dispatch/model/checks_model.go
  - packages/envoy/internal/cistore/verify_watch.go
  - packages/envoy/internal/cistore/verify_watch_test.go
  - packages/envoy/internal/cistore/verify_watch_listing_test.go
  - packages/envoy/internal/cistore/verify_watch_stall_test.go
  - packages/envoy/internal/cistore/verify_window_test.go
  - packages/envoy/internal/cistore/marks.go
  - packages/envoy/internal/cistore/marks_test.go
  - packages/envoy/dispatchwire/checks
  - packages/envoy/dispatchwire/events/checks.go
---
