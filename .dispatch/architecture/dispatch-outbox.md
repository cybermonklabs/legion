---
title: Event outbox that publishes events to NATS
parent: dispatch-platform
depends_on: {contracts: build, dispatch-docs: runtime, dispatch-duty: build, dispatch-events: build, dispatch-graph: build, dispatch-lib: build, dispatch-model: build, dispatch-store: build, dispatch-text: build, dispatch-posts: build, envoy-eventline: build, envoy-listener: build}
paths: [packages/envoy/internal/dispatch/outbox, packages/envoy/internal/dispatch/rolesend]
---

Delivery values are keyed by event id in `event_delivery_state`; outstanding schedules are in `event_delivery_queue`.
Settlement shares one statement with recipients and graph delivery rows.
The compatibility phase mirrors changed values to `events`; the gated state-only phase locks and updates state alone.
The store README defines the release and rollback gates.
