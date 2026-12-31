---
title: Event log, its safe horizon, an event's static recipients and the Envoy listener client
parent: dispatch-platform
depends_on:
  clock: build
  contracts: build
  dispatch-asks-followrows: build
  dispatch-duty: build
  dispatch-github: build
  dispatch-lib: build
  dispatch-model: build
  dispatch-store: build
  envoy: build
  envoy-listener: build
paths: [packages/envoy/internal/dispatch/events, packages/envoy/internal/dispatch/envoy, packages/envoy/internal/dispatch/recipients]
---

The relay shares its process's safe horizon and observation marks with the other live event readers, so each can reuse proof that earlier event writers have ended.
The API supplies that state rather than letting the relay create an independent horizon or set of marks.
The API depends on `events`, while the relay takes caller-supplied operations and imports no API code, keeping event transport below HTTP policy and server lifecycle.
