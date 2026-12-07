---
title: Legion daemon state
parent: dispatch-server
depends_on: [contracts, envoy-listener, dispatch-issues, dispatch-graph, dispatch-lib, dispatch-platform]
paths: [packages/envoy/internal/dispatch/legion, packages/envoy/internal/dispatch/legionfacts, packages/envoy/steprecord, packages/envoy/dispatchwire/legion, packages/envoy/dispatchwire/events/legion.go]
---
`fence.go` owns the SQL of each Legion daemon project's epoch fence (`legion_fences`, migration `20261202165325_legion_fences`).
`ReadFence` reads a project's `Fence` (`Project`, `Epoch`, `RaisedAt`, `RaisedBy`) by primary key; no row is epoch 0 with `RaisedAt` and `RaisedBy` nil.
The fence uses two two-key advisory-lock namespaces: the per-project gate (`FenceGateNamespace` `0x46454E43`, `"FENC"`, with `hashtext(project_key)`) and the fleet-wide activation lock (`FenceActivationNamespace` `0x46454E41`, `"FENA"`, with `FenceActivationKey` `0`).
`TransactionStep` builds the `store.BeforeCommit` step attached to every daemon write via `store.WithFenceStep`: in one batch of two statements (so at read committed the second statement's snapshot follows the gate wait), it checks `txid_current_if_assigned()` and `current_setting('transaction_isolation')`, takes the project gate shared only when the transaction wrote at read committed, and reads `legion_fences`.
A transaction that wrote nothing commits unchanged and is uncounted; one that wrote at another isolation level logs the project, its epoch, the fence and the level, counts `isolation` and returns `*FenceIsolationError` (`ErrFenceIsolation`); one whose epoch is below the fence counts `stale_epoch`, hands that `*StaleEpochError` to its count, which the API logs with the route, and returns it; and one at or above the fence counts `passed`.
`RaiseFence` is the sole non-migration writer of `legion_fences`: in one read-committed transaction whose lock waits are bounded by `RaiseLockTimeout` (5 s), it takes the activation lock shared, checks `processes.EarlierFenceBuilds` (returning `*FenceNotCheckedError` if any process is at `fence_protocol 0`), takes the project gate exclusively to wait out older writing transactions, re-reads the fence, writes the higher epoch when `epoch > fence.Epoch`, and commits, mapping a lock timeout (`55P03`) to `ErrFenceBusy`.
`SQLStateActivationIsolation` (`LF001`) and `SQLStateActivationBesideAFence` (`LF002`) name the SQLSTATEs the `server_processes` trigger raises against an earlier build's registration.
