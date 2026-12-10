---
title: Delivery timeline intake and reconcile
parent: dispatch-deploys
depends_on: [contracts, envoy, envoy-listener, clock, dispatch-github, dispatch-duty, dispatch-events, dispatch-model, dispatch-refs, dispatch-store]
paths: [packages/envoy/cmd/merge-window, packages/envoy/internal/dispatch/delivery, packages/envoy/internal/dispatch/mergewindow, packages/envoy/internal/dispatch/mergebot, packages/envoy/internal/dispatch/prclose]
---

The merge bot stores group and staging members in the same lowercase JSON row format,
including their delivery rank and lower stacked member. The staging-prefix index reads
that format to find both an exact tested group and a larger tested group with that prefix.
The tree-check discovery pass creates head-check intents for ended `passed` and `lands`
stagings in bounded batches, retaining each member's pull-request number and tested commit.
The staging finalizer owns departures and ref deletion, not head-check creation.

The conflict worker binds its socket before reporting its actual listening address.
Port zero therefore works for isolated whole-process tests without a free-port race.
