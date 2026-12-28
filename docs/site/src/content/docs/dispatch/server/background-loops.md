---
title: Background loops
---

The comment above `main` in [`main.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch/main.go) defines the background-work classes.
In [`cmd/dispatch`](https://github.com/cybermonklabs/legion/tree/main/packages/envoy/cmd/dispatch), the comment at each start states its class.
The code owns the class definitions and the inventory of starts; this page does not copy either.
A loop runs only in a process whose roles start it: the job table in [`roles.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch/roles.go) names each job's roles, and [Roles](/legion/dispatch/running-dispatch/#roles) lists the jobs of each role.

[`internal/dispatch/duty`](https://github.com/cybermonklabs/legion/tree/main/packages/envoy/internal/dispatch/duty) owns scheduling, leases and renewable holds.
A `duty.RunWoken` loop with no work owed and no due time waits for a wake without polling the database.

One shared **PostgreSQL listener** per process delivers notifications to document room sync and the woken loops registered with it.
Features that need their own connection can still use a separate listener.

[`internal/pglisten`](https://github.com/cybermonklabs/legion/tree/main/packages/envoy/internal/pglisten) owns the shared listener.

## The version pass

Each process with the `worker` role runs the version pass (`versions.Pass`, the job `version pass`, started by `startVersionPass` in `cmd/dispatch/startup_version_pass.go`), which stores each older document version as a delta; [Backfills](/legion/dispatch/server/backfills/#the-version-pass) says what a call does and how to read its progress.
It takes no lease and no connection of the lease pool.
Its claims keep two processes off the same document: a call claims up to 16 owed documents for 5 minutes, and gives back at its end each claim it did not finish.
The lock of the sweep's row keeps two processes off the same sweep batch, and each document's writes run under that document's room lock, the lock every version write takes.
So each such process makes its own calls, and two of them share the work.

Its first call runs 30 seconds after the boot.
It waits 2 seconds after a call that changed rows or left owed documents that no live claim holds, and 30 seconds after any other call, so a document whose work failed, whose claim holds for its 5 minutes, does not keep every such process polling.
While documents are owed, after each call it takes the hourly count of the rows the pass still owes, which at most one process an hour makes.

Two settings drive it, each read once at boot:

- `DISPATCH_VERSION_PASS=off` starts no pass, and a process with the `worker` role logs `dispatch: version pass deferred` once; unset or `on` starts it.

- `DISPATCH_TEST_VERSION_PASS_INTERVAL`, a positive Go duration taken only with `DISPATCH_TEST_HOOKS=1`, replaces all three waits, the first call's included.

Its log lines:

- `dispatch: version pass`, with `documents`, `changed`, `repointed`, `skipped`, `failed`, `owed_left` and `sweep_marked`, on a call that changed, marked or failed anything;

- `dispatch: version pass waits for every live process to read delta rows`, with `waiting`, each time the set of live processes of a build before `legion-envoy-v42.0.0`, which the pass waits for, changes to another set of one or more;

- `dispatch: version pass sweep finished`, with `marked` and `left`, once, on the call whose sweep finished;

- `dispatch: version pass left`, with `rows`, on each hourly count;

- `dispatch: version pass could not repack a document`, with `artifact` and the error, for each document whose work an error rolled back; `dispatch: version pass failed`, with the error, for a call that an error stopped outside the work of one document; and `dispatch: version pass could not count the rows it owes` for an hourly count that failed.
