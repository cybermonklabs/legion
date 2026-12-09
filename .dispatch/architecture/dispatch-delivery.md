---
title: Delivery timeline intake and reconcile
parent: dispatch-deploys
depends_on: [contracts, envoy-listener, dispatch-github, dispatch-duty, dispatch-events, dispatch-model, dispatch-refs, dispatch-store]
paths: [packages/envoy/internal/dispatch/delivery, packages/envoy/internal/dispatch/mergewindow, packages/envoy/internal/dispatch/mergebot, packages/envoy/internal/dispatch/prclose]
---

The merge bot declares staging, push, recovery and tested-tree contracts beside its
print-only records. The staging and tree-check steps are inert; the worker's staging
and ref-delete routes answer 501. Staging persistence serializes transitions on the
parent row, checks the newest push and run, and commits departures with the verdict.
Reads return the database clock with the state; push intents precede sends and each
cancelled work is counted once per push. The unique partial index permits one active
staging per repository.
The retry lookup takes the original failed run's id and preserved attempt start
time, unchanged across staging retries. The store keeps the full first-failure context.
