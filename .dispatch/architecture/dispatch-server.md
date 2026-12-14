---
title: Dispatch server
parent: envoy
depends_on: [envoy-listener, contracts, dispatch-api, dispatch-architecture, dispatch-auth, dispatch-delivery, dispatch-docs, dispatch-duty, dispatch-embedqueue, dispatch-events, dispatch-legion, dispatch-model, dispatch-outbox, dispatch-pmdoc, dispatch-redeliver, dispatch-refs, dispatch-store, dispatch-text, dispatch-textversions]
---

The server runs the merge-state reader beside its other GitHub loops when NATS and the GitHub App key are configured.
Readers claim due records individually, batch queries by repository and retain newer triggers when an older answer returns.
The listener owns subscription interest and conflict publication; Dispatch owns authoritative repository discovery and merge-state reads.

