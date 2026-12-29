---
title: Event log, its safe horizon and the Envoy listener client
parent: dispatch-platform
depends_on: {contracts: build, dispatch-model: build, dispatch-store: build, clock: build, dispatch-lib: build, envoy: build, envoy-listener: build, dispatch-duty: build}
paths: [packages/envoy/internal/dispatch/events, packages/envoy/internal/dispatch/envoy]
---

The event stream relay and its marks live in `events`.
The API supplies its pool, horizon, boot mark, log reader, encoder, replay limit, logger and shutdown error through `RelayDeps`.
The relay imports nothing from `api`.
