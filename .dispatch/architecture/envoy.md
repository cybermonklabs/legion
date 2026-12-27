---
title: Envoy
parent: legion
depends_on: {contracts: build, broker-client: build, claude-envoy-bridge: runtime, clock: build, daemon: runtime, daemon-api: runtime, dispatch-app: runtime, dispatch-delivery: build, dispatch-graph: build, dispatch-lib: runtime, dispatch-loadtest: runtime, dispatch-platform: build, dispatch-pmdoc: runtime, dispatch-web: build, envoy-ci-evidence: build, envoy-client: build, envoy-infra: runtime, envoy-intake: build, envoy-listener: build, pgmigrate: build, pi-envoy: runtime, pi-legion: runtime, pi-shared: runtime, release-engineering: runtime, weborigin: build}
paths: [packages/envoy]
---

Broker tests admit IO give-up only for their own declared development backend and test-enabled build.
A diagnostic's backend declaration admits that process; it identifies no remote broker's store and opens no store.
An unset give-up adds no store requirement to in-pod diagnostics.
Nil clocks retain product IO bounds, while an admitted process clock replaces the judge's HTTP, sender, startup and access-read bounds.
The judge's clients, startup aggregate and access reads share one constructor-owned clock, including access reads with no Dispatch URL.
The shared Dispatch reader also serves judge runs and assignee lookups, whose earlier parent cancellation remains authoritative.
Sender clock injection stays internal, and token, proof, grant and hold lifetimes keep their real clocks.
