---
title: Envoy listener
parent: envoy
depends_on: {contracts: build, clock: build, daemon: runtime, dispatch-platform: runtime, dispatch-checks: build, dispatch-deploys: build, envoy-ci-evidence: build, envoy-client: runtime, pi-envoy: runtime, envoy: build, claude-envoy-bridge: runtime}
paths: [packages/envoy/cmd/listener, packages/envoy/cmd/natstail, packages/envoy/cmd/envoy-probe, packages/envoy/alertrules, packages/envoy/alerts, packages/envoy/internal/webhook, packages/envoy/internal/routing, packages/envoy/internal/session, packages/envoy/internal/kvwatch, packages/envoy/internal/bus, packages/envoy/internal/cistore, packages/envoy/internal/store, packages/envoy/internal/oidc, packages/envoy/internal/dedupe, packages/envoy/internal/verify, packages/envoy/internal/metrics, packages/envoy/internal/logging, packages/envoy/internal/id, packages/envoy/internal/config, packages/envoy/internal/roleframe, packages/envoy/internal/frameprojects, packages/envoy/internal/rolenotice, packages/envoy/internal/integration, packages/envoy/internal/smoke, packages/envoy/internal/testnats, packages/envoy/internal/listenertest, docs/testing/a-request-after-a-delete-on-a-cluster.md]
---
