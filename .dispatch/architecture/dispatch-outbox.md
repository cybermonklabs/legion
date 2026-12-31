---
title: Event outbox that publishes events to NATS
parent: dispatch-platform
depends_on:
  clock: build
  contracts: build
  dispatch-asks: build
  dispatch-asks-rows: build
  dispatch-docs: runtime
  dispatch-duty: build
  dispatch-events: build
  dispatch-graph: build
  dispatch-lib: build
  dispatch-model: build
  dispatch-posts: build
  dispatch-store: build
  dispatch-text: build
  envoy: build
  envoy-eventline: build
  envoy-listener: build
paths: [packages/envoy/internal/dispatch/outbox, packages/envoy/internal/dispatch/rolesend]
---

Delivery values are keyed by event id in `event_delivery_state`; outstanding schedules are in `event_delivery_queue`.
Settlement shares one statement with recipients and graph delivery rows.
One settlement writes every owner whose last answer is in by then, and the answers that arrive while it runs are taken before the next one.
A settlement that the database refuses for its data is written again owner by owner within the same time limit, so only the owner whose data is refused stays unrecorded.
After any other failure, every owner not yet recorded stays unrecorded.
The events of an owner left unrecorded are sent again under the same message ids.
The compatibility phase mirrors changed values to `events`; the gated state-only phase updates state alone.
In both phases settlement locks its events in id order before their state.
The store README defines the release and rollback gates.
