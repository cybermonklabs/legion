---
title: Delivery timeline intake and reconcile
parent: dispatch-deploys
depends_on: [contracts, envoy, clock, envoy-listener, daemon-api, dispatch-checks, dispatch-github, dispatch-duty, dispatch-events, dispatch-graph, dispatch-issues, dispatch-legion, dispatch-model, dispatch-platform, dispatch-refs, dispatch-store, dispatch-text]
paths: [packages/envoy/cmd/merge-window, packages/envoy/internal/dispatch/delivery, packages/envoy/internal/dispatch/mergewindow, packages/envoy/internal/dispatch/mergebot, packages/envoy/internal/dispatch/prclose]
---

A selected staging run that disappears from a successfully read run list after
the start grace counts as cancelled start work. Its selected run id remains in
the cancellation record, so the third disappearance uses the existing cancel
limit and cooldown rather than blocking the repository.
