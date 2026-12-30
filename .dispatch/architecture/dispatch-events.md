---
title: Event log, its safe horizon, an event's static recipients and the Envoy listener client
parent: dispatch-platform
depends_on:
  clock: build
  contracts: build
  dispatch-asks-followrows: build
  dispatch-github: build
  dispatch-lib: build
  dispatch-model: build
  dispatch-store: build
  envoy: build
  envoy-listener: build
paths: [packages/envoy/internal/dispatch/events, packages/envoy/internal/dispatch/envoy, packages/envoy/internal/dispatch/recipients]
---

The append creates keyed event delivery state in the event transaction, including publication time for events complete on insert.
`SeedDeliveryState` observes the safe horizon before the store copies a bounded legacy page, so a late lower-id commit cannot fall behind the seed cursor.
The migration records the highest legacy event id after waiting for earlier writers, so seeding can finish without scanning a growing tail.
