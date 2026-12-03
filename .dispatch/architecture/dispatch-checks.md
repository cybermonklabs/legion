---
title: Dispatch checks and results
parent: dispatch-server
depends_on: [dispatch-documents, dispatch-issues, dispatch-github, dispatch-lib, dispatch-platform]
paths:
  - packages/envoy/internal/dispatch/cireconcile
  - packages/envoy/internal/dispatch/evals
  - packages/envoy/internal/dispatch/specresults
  - packages/envoy/internal/dispatch/zzancestor
  - packages/envoy/internal/dispatch/zzancestor/only
  - packages/envoy/internal/cistore/verify_watch.go
  - packages/envoy/internal/cistore/verify_watch_test.go
  - packages/envoy/internal/cistore/verify_watch_listing_test.go
  - packages/envoy/internal/cistore/verify_watch_stall_test.go
  - packages/envoy/internal/cistore/marks.go
  - packages/envoy/internal/cistore/marks_test.go
  - packages/envoy/dispatchwire/checks
  - packages/envoy/dispatchwire/events/checks.go
---
The checks module reconciles CI observations and reads and reports the results of evaluation and specification checks.
Its layer in the module order is `L5`.
It claims the two files of the listener's `internal/cistore` whose exported names only the CI reconcile uses, each with its test files: `verify_watch.go`, the watch of the verify requests (`NewVerifyWatch`, which `cmd/dispatch` starts for `cireconcile`), and `marks.go`, the read of the webhook marks of the CI records (`Writer.ReadMarks`, which `cireconcile` calls).
Every other file of that package stays with `envoy-listener`, except `reader.go`, which `dispatch-deploys` claims.
