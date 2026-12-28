# Agent Substrate test fixture

`atefake` runs the Agent Substrate Control service for tests of Legion's actor runtime and session owners.
A test imports `github.com/sjawhar/legion/atefake` and drives the fake with the generated client; `legion-atefake` exposes the same server to local users.
Beyond the Go standard library, the fixture depends on the fork's generated `ateapi` stubs, gRPC and Protobuf.
It imports no daemon or Envoy code, and no production binary imports the fixture.

## Execution and records

A worker record names a local slot; node state separately models whether its control process answers or its Node object exists.
Deleting a worker record releases its assignment without proving that the old execution ended.
The delete leaves an actor with an operation in progress assigned, keeps the record, and fails as `Aborted` for a retry.
If a node still answers, the fake can stop its process.
If the Node object is missing when a running or crashed actor reverts, the fake keeps any old execution under its own cleanup until exit, the end of a termination budget that signaled it, or server shutdown.
This lets recovery tests detect a second execution when an owner mistakes a missing Kubernetes record for a stopped machine.
As in Agent Substrate, an actor keeps its newest snapshot and its latest completed upload, and a revert returns to the latest completed upload.
A resume on another node completes the newest snapshot's upload when the old node answers, and forgets the copy on that node.
A suspended actor's frozen process represents only its newest snapshot, so a revert keeps it only when that snapshot's upload completed.
After a revert to an older upload, the next resume starts PID 1 again on the same volume.

Draining changes placement, not the lifetime of running actors.
A retried resume whose assigned worker is draining or no longer matches the actor's selectors crashes the actor, as Agent Substrate does.
Tests that need the worker shutdown signals call `TerminateWorker` separately.
At the end of the termination budget, the shutdown stops each process it signaled unless the actor has been suspended or resumed since, even when the worker record was deleted meanwhile.

The fixture runs commands as local processes, not as virtual machines.
It can freeze live memory, but it cannot restore the memory of a dead process.
Each freeze or thaw of a process tree, and each wait for it to exit after SIGKILL, ends at `Config.ProcessTimeout`, one minute by default; a freeze or thaw past it fails with `ErrFreezeTimeout` and leaves the actor in SUSPENDING or RESUMING for a retry.
List calls page as the fork does: at most 1,000 rows a page, a token bound to its list and scope, and each page continuing after the last returned key. `paging.go` copies the fork's page token and page size code, which Go's internal rule keeps from being imported; `TestPagingCopiesTheFork` compares the copy with the pinned fork's source.
Egress policies are stored for read-back, not enforced.

## Build and dependencies

The fixture has its own `go.work` because adding the fork to the root workspace would raise the versions of Kubernetes libraries and Testcontainers in shipped modules.
Bazel imports the Control stubs with `go_deps.module` and an `archive_override` of the same Go module zip that the fixture's `go.mod` selects.
The descriptor pin test checks the generated schema linked by each build against the same fork cut.
The fixture's Go module pins the dependencies it shares with the root workspace to the same versions.

This test-only package has no note in `.dispatch/architecture/`.
