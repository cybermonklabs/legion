---
title: The Legion fence
---

A project's Legion fence is the highest epoch that a leader of its Legion daemon raised it to, and 0 before the first raise.
Dispatch refuses a write of that daemon that names an older epoch, or none once the fence is above 0, so a daemon that lost its lead cannot write over the new leader.
[Dispatch's architecture record](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/ARCHITECTURE.md) says what the fence guarantees and which work it does not cover.

## Going back past a standing fence

Once a row of `legion_fences` holds an epoch above 0, do not roll Dispatch back past the release that brought the fence.
That release is then the rollback floor, in place of the older one that [Running Dispatch](/legion/dispatch/running-dispatch/#migrations) names.
A trigger of the database refuses the registration of an earlier build (SQLSTATE `LF002`), so that build exits at its start: only the database can hold back a build that never reads the fence.
To go back past it, first delete every row of `legion_fences`.
That leaves every daemon unfenced until it raises its fence again.

Finish the one-time fills of an older database ([Migrations](/legion/dispatch/running-dispatch/#migrations)) before the first raise of a fence: `legion-envoy-v51.1.1`, which runs them, cannot start once a fence stands.

## A raise waits for every server process

A raise to a higher epoch answers `503 FENCE_NOT_CHECKED`, and names the processes, while a process of a build that does not check the fence is registered, because that process would still commit a deposed daemon's writes.
A process stopped as a deploy stops it deletes its registration.
A process of such a build that ends without that holds the raise back until a `worker` process prunes it, 10 to about 11 minutes after its last heartbeat.

One gap is accepted: a process of an earlier build whose registry connection alone fails for 10 minutes is pruned while it still serves, so after a raise it commits unfenced writes until it stops.

Write a process's row of `server_process_fence_protocols` before its `server_processes` row, in a statement of its own: the trigger on the second must see the first, and two writes of one statement give no such order.
Take the lock of the process's own `server_processes` row before both, so that a prune either waits for the registration or takes both rows before it.

## A daemon's write

A write whose token proves the session `legion-daemon:<PROJECT>`, or proves another session and names that daemon in `act`, is decided by the daemon's project's fence.
The daemon's own token is judged also where it writes another project's issue, so a daemon that lost its lead is refused wherever it writes.
Such a write can name its epoch in the request header `Legion-Epoch: <PROJECT>/<epoch>`, and a new leader raises the fence with `PUT /api/v1/projects/{key}/legion/fence`.
The Legion daemon does neither yet, so the fence of its project stays 0.
While the fence is 0, a write with no header passes, so that a daemon from before the fence keeps working until a leader raises it.
Dispatch ignores the header on a write of any other credential, and only counts it, because that credential proves no Legion daemon made the write.

When the daemon acts for another session, the record of that session's person is part of the write, because it can change who may read that session.
Dispatch records it after the first fence check, in its own transaction that checks the fence before committing.
The broker's answer is checked again after that record if it expired while waiting for the person's session-owner lock.
If that answer no longer attests the same session authority, Dispatch refuses the content rather than using the permissions checked before the wait.
The record of the daemon's own session, and records made by reads or ordinary session credentials, keep their order before the fence.

Open each transaction of a daemon's write through the store's pool, at read committed.
The check in front of the handler cannot see a raise that lands while the write runs, so only the check before each `COMMIT` refuses the rest of that write; what committed before the raise stays.
A refused commit can fail a document room, which then reloads the stored document; until it has, other operations on that document can answer `503 DOC_SERVICE_UNAVAILABLE`.

## The same write from the next leader

`409 STALE_EPOCH` is not stored under an `Idempotency-Key`, because it holds for the refused write's epoch alone: a later leader sends the same write under the same key at the fence's epoch, and it runs.
Where a part of the refused write had committed and marked the key, the repeat of a status change runs the steps it still owes, and the repeat of any other write is answered from its recovery point or `409 KEY_COMMITTED`.

## The role-holder set's revision

An earlier build ignores the `expected_revision` of an issue's role-holder set and stores the set whatever its revision, so a client sends it only once no such build serves.

## Counters

`envoy_dispatch_legion_fence_checks_total` counts each check of a write, by `check` and `outcome`, and `envoy_dispatch_legion_fence_raises_total` the raises, by `outcome`.
A `stale_epoch` that keeps rising means that a daemon still writes at an older epoch, or names none.
Neither names a project, because anyone who reaches the port can read `/metrics`.
