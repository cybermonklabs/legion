---
title: Envoy listener
parent: envoy
depends_on: {contracts: build, clock: build, daemon: runtime, dispatch-platform: build, dispatch-checks: build, dispatch-deploys: build, envoy-ci-evidence: build, envoy-client: runtime, pi-envoy: runtime, envoy: build, claude-envoy-bridge: runtime}
paths: [packages/envoy/cmd/listener, packages/envoy/cmd/natstail, packages/envoy/cmd/envoy-probe, packages/envoy/alertrules, packages/envoy/alerts, packages/envoy/internal/webhook, packages/envoy/internal/routing, packages/envoy/internal/session, packages/envoy/internal/kvwatch, packages/envoy/internal/bus, packages/envoy/internal/cistore, packages/envoy/internal/store, packages/envoy/internal/oidc, packages/envoy/internal/dedupe, packages/envoy/internal/verify, packages/envoy/internal/metrics, packages/envoy/internal/logging, packages/envoy/internal/id, packages/envoy/internal/config, packages/envoy/internal/integration, packages/envoy/internal/smoke, packages/envoy/internal/testnats, packages/envoy/internal/listenertest, packages/envoy/internal/census, docs/testing/a-request-after-a-delete-on-a-cluster.md]
---

Dispatch item delivery uses the current receiving registration's authenticated credential, not the sender or the session's earlier authors.
The final relay and kept-role release use current canonical item authorization and withhold a copy when its verdict is unreadable.
Only fresh authoritative all-public status skips the item check.

Registration and role claims report new receiving-credential facts to Dispatch's canonical session-use writer.
Changes announce `events.SessionAccessChannel` in the committing transaction.
Registration replies are not a pre-frame barrier for direct-NATS producers, and reports do not reconstruct unreported uses.
Recording-failure compatibility, standalone operation and complete historical session-use protection remain unresolved.
