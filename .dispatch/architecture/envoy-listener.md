---
title: Envoy listener
parent: envoy
depends_on:
  clock: build
  contracts: build
  daemon-api: runtime
  daemon-workflow: runtime
  dispatch-api: runtime
  dispatch-app: runtime
  dispatch-checks: build
  dispatch-delivery: build
  dispatch-deploys: build
  dispatch-model: runtime
  dispatch-outbox: runtime
  dispatch-platform: runtime
  dispatch-projects: runtime
  dispatch-telemetry: runtime
  dispatch-text: runtime
  envoy: build
  envoy-ci-evidence: build
  envoy-client: runtime
  envoy-eventline: build
  envoy-intake: build
  envoy-read-service: build
  envoy-role-service: build
  pi-envoy: runtime
  release-engineering: runtime
paths: [packages/envoy/cmd/listener, packages/envoy/cmd/natstail, packages/envoy/cmd/envoy-probe, packages/envoy/alertrules, packages/envoy/alerts, packages/envoy/internal/webhook, packages/envoy/internal/routing, packages/envoy/internal/session, packages/envoy/internal/sessionpath, packages/envoy/internal/kvwatch, packages/envoy/internal/bus, packages/envoy/internal/cistore, packages/envoy/internal/copyform, packages/envoy/internal/copyrules, packages/envoy/internal/credentialform, packages/envoy/internal/store, packages/envoy/internal/oidc, packages/envoy/internal/dedupe, packages/envoy/internal/verify, packages/envoy/internal/metrics, packages/envoy/internal/logging, packages/envoy/internal/id, packages/envoy/internal/config, packages/envoy/internal/holdermail, packages/envoy/internal/roleframe, packages/envoy/internal/rolenotice, packages/envoy/internal/rolerules, packages/envoy/internal/frameprojects, packages/envoy/internal/visible, packages/envoy/internal/integration, packages/envoy/internal/smoke, packages/envoy/internal/testnats, packages/envoy/internal/listenertest, packages/envoy/listenerservertest, packages/envoy/internal/refusal]
---
