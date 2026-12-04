---
title: Delivery timeline intake and reconcile
parent: dispatch-server
depends_on: {contracts: build, envoy-listener: build, dispatch-auth: build, dispatch-duty: build, dispatch-events: build, dispatch-model: build, dispatch-refs: build, dispatch-store: build}
paths: [packages/envoy/internal/dispatch/delivery, packages/envoy/internal/dispatch/mergewindow]
---
The record of pull requests, workflow runs and deploys that the Delivery page reads. The intakes take the GitHub events that Envoy relays over NATS. The reconcile reads GitHub on a timer and catches up what no event delivered. For the repositories that `DISPATCH_MERGE_WINDOW_REPOS` names, the intake also records the facts of the merge window: reviews, check settlements, merge queue moves, draft flags, stacks and merge groups. `mergewindow` judges whether a pull request may merge now or must wait for a ready pull request of higher delivery rank that it would conflict with.
