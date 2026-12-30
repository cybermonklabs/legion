---
title: Envoy listener
parent: envoy
depends_on:
  claude-envoy-bridge: runtime
  clock: build
  contracts: build
  daemon: runtime
  dispatch-checks: build
  dispatch-deploys: build
  dispatch-platform: runtime
  dispatch-projects: build
  envoy: build
  envoy-ci-evidence: build
  envoy-client: runtime
  envoy-eventline: build
  pi-envoy: runtime
  privacy-entry: build
paths: [packages/envoy/cmd/listener, packages/envoy/cmd/natstail, packages/envoy/cmd/envoy-probe, packages/envoy/alertrules, packages/envoy/alerts, packages/envoy/internal/webhook, packages/envoy/internal/routing, packages/envoy/internal/session, packages/envoy/internal/kvwatch, packages/envoy/internal/bus, packages/envoy/internal/cistore, packages/envoy/internal/store, packages/envoy/internal/oidc, packages/envoy/internal/dedupe, packages/envoy/internal/verify, packages/envoy/internal/metrics, packages/envoy/internal/logging, packages/envoy/internal/id, packages/envoy/internal/config, packages/envoy/internal/roleframe, packages/envoy/internal/frameprojects, packages/envoy/internal/integration, packages/envoy/internal/smoke, packages/envoy/internal/testnats, packages/envoy/internal/listenertest, packages/envoy/listenerservertest, docs/testing/a-request-after-a-delete-on-a-cluster.md]
---

The listener classifies Slack channel and thread subjects by the literal channel ID using the current private-project entry snapshot.
Unknown channel ownership delays only the affected messages.
Relay delivery applies the original project-check time; stopped-follower wakes use the last recorded scope.
Trusted channel origins are retained when their removal would change that decision.
