---
title: Event log, its safe horizon and the Envoy listener client
parent: dispatch-server
depends_on: {contracts: build, dispatch-model: build, dispatch-store: build}
paths: [packages/envoy/internal/dispatch/events, packages/envoy/internal/dispatch/envoy]
---
`events` holds the event log of Dispatch and the in-process fan-out of the events that this process commits. Nearly every write of the server appends an event to the log in its own transaction. Event ids do not come in commit order, so a reader that pages the log by a global id cursor reads only up to the safe horizon (`events.Horizon`). Every event at or below that horizon is final. `internal/dispatch/envoy` is Dispatch's client for the Envoy listener's control API: it reads sessions, roles, agents and interests, unsubscribes a session from topics, and sends frames to sessions.
