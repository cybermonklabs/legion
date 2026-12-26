---
title: Envoy infrastructure
parent: envoy
depends_on: {clock: build, contracts: build, dispatch-delivery: build, dispatch-legion: build, envoy: build, envoy-ci-evidence: runtime, envoy-listener: build, release-engineering: runtime, weborigin: build}
paths: [packages/envoy/infra]
---

The infrastructure component checks the configured worst-case database connections before rendering a rollout.
Its account includes new and surge pods, the larger of the previous and desired replica counts still terminating, and two migration Jobs when migration runs separately.
Each declared role's budget and other process kind must also fit the instance after the other databases' reserve and PostgreSQL's reserved connections.

The component gives the server its budget and process count so the executable can refuse an over-budget start before opening a pool.
Migration Jobs receive neither setting, since their entrypoint does not implement that server-start check.
The database's role default and the server's per-caller database-time charge remain runtime responsibilities, not estimates derived by the renderer.
