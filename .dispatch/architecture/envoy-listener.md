---
title: Envoy listener
parent: envoy
depends_on: [contracts, clock, dispatch-platform, dispatch-checks, envoy-ci-evidence, pi-envoy, claude-envoy-bridge]
paths: [packages/envoy/cmd/listener, packages/envoy/cmd/natstail, packages/envoy/internal/webhook, packages/envoy/internal/routing, packages/envoy/internal/session, packages/envoy/internal/kvwatch, packages/envoy/internal/bus, packages/envoy/internal/cistore, packages/envoy/internal/store, packages/envoy/internal/oidc, packages/envoy/internal/dedupe, packages/envoy/internal/verify, packages/envoy/internal/metrics, packages/envoy/internal/logging, packages/envoy/internal/id, packages/envoy/internal/config, packages/envoy/internal/integration, packages/envoy/internal/smoke, packages/envoy/internal/testnats, packages/envoy/internal/listenertest, docs/testing/a-request-after-a-delete-on-a-cluster.md]
---

The GitHub webhook listener records merge-state reads owed by head or base pushes for subscribed pull requests.
Its interest scan discovers subscriptions and renews their leases without periodically reading GitHub.
Once Dispatch confirms a conflict, the listener stores one copy per head and subscribed session on that session's durable inbox, with the pull-request merge-state topic as its logical address.
Configured repository moves preserve notification identities and former-topic subscriptions.
Merge-state store readiness is independent of the existing webhook routes; readiness refreshes retained subscribed records before publishing decisions.

