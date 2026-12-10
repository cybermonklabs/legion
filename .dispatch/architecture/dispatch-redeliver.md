---
title: GitHub webhook redelivery
parent: dispatch-platform
depends_on: [envoy-listener, dispatch-github, dispatch-duty]
paths: [packages/envoy/internal/dispatch/redeliver]
---

Dispatch's sweep of the GitHub App webhook's failed deliveries, which keeps its records, its index and its cursor in the key-value bucket `envoy_webhook_redelivery`.
The bucket's key `stopped` is the stopped marker of the hand-over to webhook intake: a replica under `DISPATCH_CI_LOOPS=intake` writes it once it holds the three CI loops' locks and no live process runs the loops, and again every 10 minutes while it holds them.
No sweep reads or writes the marker, `envoy-dispatch redeliver-webhooks` refuses to run while it exists, and once the intake processor reads it, the processor's App-hook sweep keeps the bucket's records in this sweep's format (`envoy-intake`).
