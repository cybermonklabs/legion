---
title: Envoy
parent: legion
<<<<<<< 45bc301013dc8f1ed3c2244badc9bb5e4ee68b6f
depends_on: [contracts, broker-client, claude-envoy-bridge, clock, daemon, daemon-api, dispatch-app, dispatch-delivery, dispatch-graph, dispatch-lib, dispatch-platform, dispatch-pmdoc, dispatch-store, dispatch-web, envoy-client, envoy-listener, pgmigrate, pi-envoy, pi-legion, pi-shared, release-engineering, weborigin]
=======
depends_on: {contracts: build, broker-client: build, claude-envoy-bridge: runtime, clock: build, daemon: runtime, daemon-api: runtime, dispatch-app: runtime, dispatch-delivery: build, dispatch-lib: runtime, dispatch-platform: build, dispatch-pmdoc: runtime, dispatch-store: runtime, dispatch-web: build, envoy-client: build, envoy-listener: build, pgmigrate: build, pi-envoy: runtime, pi-legion: runtime, pi-shared: runtime, release-engineering: runtime, weborigin: build}
>>>>>>> 162b61e30f967444ede8e8b9fc45cd9d321f3d83
paths: [packages/envoy]
---
