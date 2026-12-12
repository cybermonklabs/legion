---
title: Postgres store and migrations
parent: dispatch-platform
depends_on: [clock, contracts, dispatch-auth, dispatch-broadcast, dispatch-duty, dispatch-github, dispatch-model, dispatch-platform, pgmigrate]
paths: [packages/envoy/internal/dispatch/store, packages/envoy/internal/dispatch/store/migrations, packages/envoy/internal/dispatch/asof]
---
Request identity errors name the failed step, never the person or login.
This applies to `PgPeopleStore.Record`, `Membership`, `Confirm`, `ConfirmSubject`, `End` and `EndSubject`, and `PgSessionStore.CurrentSessionGeneration` and `RevokeSessions`.
The identity layer passes these errors through, and the API logs errors it cannot classify in full.
Including an email there would expose the caller's identity header in the operator's log.
The sign-in's own steps and the boot's sweep still name the person.

The shared pool has 64 connections (`sharedPoolSize`), and the serving API's write limiter has 48 slots (`dispatch-write-limit`).
`Pool` enforces that limit through `store/write_slot.go` whenever the context carries a limiter (`WithWriteLimiter`).
The API installs the limiter on write requests and sockets, and `server.begin` installs its server's limiter on every transaction it opens.
Before obtaining a connection, a transaction that may write takes a slot, regardless of which package opens it.
The transaction returns the slot at commit or rollback.
`Acquire` and `AcquireFunc` hold a slot until connection release.
`writeSlotReleaser`, the release tracer that `Open` installs last, returns that slot.

A hijacked connection never returns to the pool.
A path that may hijack a limited connection must first return its slot with `ReleaseWriteSlot`.
For example, docs' `freeRoomLock` does this before `duty.FreeSessionLock`.
Read-only transactions take no slot.
`WithTransactionTracking` records the request's existing hold, so another begin or acquire under that mark takes no second slot.

`WithoutCallerWriteDeadline` removes both the caller deadline mark and the limiter.
The server's own work therefore takes no slot except where it opens a transaction through `server.begin`.
Work that constructs a separate server uses that server's limiter, not the serving server's limiter.

`lockOwnersAt` bounds every read-phase owner-lock wait of a caller's write by `CallerWriteDeadline`.
`docs.WithCallerRequest` sets that deadline through `WithCallerWriteDeadline` at request start plus `docs.WriteRequestBound` (45 s).
The bound applies whether the context has a `Done` channel or not.
If the lock is not granted by then, the wait fails with that deadline and the transaction rolls back without a write.
This bound does not limit the write-phase lock retake (`QueueLockOwner`) or the commit.
The caller's mark survives a keyed run's context and `context.WithoutCancel`.
The server's own work clears the mark to zero with `WithoutCallerWriteDeadline` and waits only on its own context, including any deadline of its own.
