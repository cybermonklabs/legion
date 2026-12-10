---
title: Delivery timeline intake and reconcile
parent: dispatch-deploys
depends_on: [contracts, envoy, envoy-listener, clock, dispatch-github, dispatch-duty, dispatch-events, dispatch-model, dispatch-refs, dispatch-store]
paths: [packages/envoy/cmd/merge-window, packages/envoy/internal/dispatch/delivery, packages/envoy/internal/dispatch/mergewindow, packages/envoy/internal/dispatch/mergebot, packages/envoy/internal/dispatch/prclose]
---

The bot's print/outcome, staging and tree-check loops use separate store and
GitHub-read interfaces. Shared cause attribution takes only failed-target and
member-change reads; report-only queries are not part of the bot's store contract.
