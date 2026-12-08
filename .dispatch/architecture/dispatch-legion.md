---
title: Legion daemon state
parent: dispatch-server
depends_on: [contracts, envoy-listener, dispatch-issues, dispatch-graph, dispatch-lib, dispatch-platform]
paths: [packages/envoy/internal/dispatch/legion, packages/envoy/internal/dispatch/legionfacts, packages/envoy/steprecord, packages/envoy/dispatchwire/legion, packages/envoy/dispatchwire/events/legion.go]
---
A state message of a closing or private project is stored on the lane's private form, `private.<P>.notifications.legion.<token>.state`, as the listener stores every message of such a project, and the intake takes those messages from a second held durable, `legion-state-private-events` (`bus.DispatchLegionStatePrivateDurable`), whose one filter is `private.*.notifications.legion.*.state`.
It is a durable of its own because a second filter on `legion-state-events` would change that durable's create subject, which the grant of a build before it does not hold.
Each durable keeps its own counts in the intake (`formDurable`) and has its own bus client (`dispatch-legion-intake`, `dispatch-legion-private-intake`), its own hold and its own three lease callers (`ReserveLeases`), so the intake reserves six connections of the lease pool and the pool holds 36 (`store.LeasePoolSize`).
A message of either form is keyed, counted and recorded for the project its payload names, on the project's runner of the durable it arrived on (`durableOf`).
A grant that refuses a take-over call of the private durable (`bus.ErrPublishDenied`) is logged at WARN at once and then at most once a minute (`delivery.RefusedDurableLine`), and the durable's next attempt waits a minute (`delivery.WithRefusalWait`), while the public durable keeps delivering.
A project's starting point runs on the durable of its form as the database holds it (`configuredForms`, `durableOfForm`): the private durable for a project that is private or closing, the public durable for every other, the same in every process.
Around a switch of the project's form, or on two processes holding one durable each, a project can have a runner on each durable for a moment, so a whole read whose snapshot is older than what the cursor already holds records nothing (`cursor.holdsPast`): no observation, no `legion_reads` row and no move of the cursor but its `last_read_started_at`, every reason the cursor owes stays owed, and the intake logs `legion intake: a whole read's snapshot is older than what the project's cursor already holds, so it is not recorded` at INFO.
The read rule takes such a read as one not made.
