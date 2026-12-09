---
title: Delivery timeline intake and reconcile
parent: dispatch-deploys
depends_on: [contracts, envoy-listener, dispatch-github, dispatch-duty, dispatch-events, dispatch-model, dispatch-refs, dispatch-store]
paths: [packages/envoy/internal/dispatch/delivery, packages/envoy/internal/dispatch/mergewindow, packages/envoy/internal/dispatch/mergebot, packages/envoy/internal/dispatch/prclose]
---

The merge bot declares staging, push, recovery and tested-tree contracts beside its
print-only records. The staging and tree-check steps are inert; the worker's staging
and ref-delete routes answer 501. Staging readers and store methods return errors
until their implementations are supplied.
The retry lookup takes the original failed run's id and preserved attempt start
time, unchanged across staging retries. The store keeps the full first-failure context.
