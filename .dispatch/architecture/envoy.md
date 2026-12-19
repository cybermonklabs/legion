---
title: Envoy
parent: legion
depends_on: [contracts, broker-client, claude-envoy-bridge, clock, daemon, daemon-api, dispatch-app, dispatch-delivery, dispatch-graph, dispatch-lib, dispatch-platform, dispatch-pmdoc, dispatch-store, dispatch-web, envoy-client, envoy-listener, pgmigrate, pi-envoy, pi-legion, pi-shared, release-engineering, weborigin]
paths: [packages/envoy]
---

Dispatch's Go log readers share the public `dispatchlog` package, which imports neither `testing` nor an `internal` package so the daemon and production tools can use it.
