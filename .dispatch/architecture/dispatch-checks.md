---
title: Dispatch checks and results
parent: dispatch-server
depends_on: [dispatch-documents, dispatch-issues, dispatch-github, dispatch-lib, dispatch-platform]
paths:
  - packages/envoy/internal/dispatch/cireconcile
  - packages/envoy/internal/dispatch/evals
  - packages/envoy/internal/dispatch/specresults
  - packages/envoy/internal/cistore/verify_watch.go
  - packages/envoy/internal/cistore/verify_watch_test.go
  - packages/envoy/internal/cistore/verify_watch_listing_test.go
  - packages/envoy/internal/cistore/verify_watch_stall_test.go
  - packages/envoy/internal/cistore/marks.go
  - packages/envoy/internal/cistore/marks_test.go
  - packages/envoy/dispatchwire/checks
  - packages/envoy/dispatchwire/events/checks.go
---
Each Dispatch process shares one `cistore.VerifyWatch` across CI reconcile passes (`newCIVerifyWatch`, `Writer.VerifyRequests`).
Its filtered consumer watches `verifyRequestKeys` and `bus.BarrierKey` (`kvwatch.Watcher.watchKeys`, `bus.KeyValue.WatchKeysAndBarrier`).
A read sweeps missing requests only after its consumer passes the barrier and the leader verifies unmarked keys (`kvwatch.Watcher.finishSettle`).
The barrier never becomes a verify-request row or listing entry (`kvwatch.Watcher.passBarrier`, `verifyCache.Apply`).
