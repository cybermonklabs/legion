# Agent Substrate test fixture

`atefake` runs the Agent Substrate Control service for tests of Legion's actor runtime and session owners.
A test imports `github.com/sjawhar/legion/atefake` and drives the fake with the generated client; `legion-atefake` exposes the same server to local users.
Beyond the Go standard library, the fixture depends on the fork's generated `ateapi` stubs, gRPC, Protobuf, and the Kubernetes validation library and SPIFFE ID parser that the fork's request validation calls.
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
A suspended actor with no snapshot on a node is already at its latest completed upload, as a new actor and a reverted one are: a revert of it with a matching `uid` guard returns it as it is, so a retry of a finished revert succeeds, and a revert without a `uid` guard fails as `FailedPrecondition`, as in Agent Substrate.

Draining changes placement, not the lifetime of running actors.
A retried resume whose assigned worker is draining or no longer matches the actor's selectors crashes the actor, as Agent Substrate does.
Tests that need the worker shutdown signals call `TerminateWorker` separately.
At the end of the termination budget, the shutdown stops each process it signaled unless the actor has been suspended or resumed since, even when the worker record was deleted meanwhile.

The fixture runs commands as local processes, not as virtual machines.
It can freeze live memory, but it cannot restore the memory of a dead process.
Each freeze or thaw of a process tree, and each wait for it to exit after SIGKILL, ends at `Config.ProcessTimeout`, one minute by default; a freeze or thaw past it fails with `ErrFreezeTimeout` and leaves the actor in SUSPENDING or RESUMING for a retry.
List calls page as the fork does: at most 1,000 rows a page, a token bound to its list and scope, each page continuing after the last returned key, and a negative page size refused by the pager as the fork's store refuses it.
Egress policies are stored for read-back, not enforced.

## Parity with the fork

The fake matches the pinned fork in three areas:

1. Request validation.
   Each Control RPC that the fake serves first refuses a request that carries a field the fork has no descriptor for,
   with the fork's `internal/ateinterceptors` check
   and the exception for a resource's `status` on an `Update` call that its server sets (`cmd/ateapi/internal/server/server.go`).
   It then runs the fork's own request validation:
   the metadata scrub of `cmd/ateapi/internal/controlapi/validate.go`,
   the defaults of `cmd/ateapi/internal/defaults`
   and the request validator of `cmd/ateapi/internal/apivalidation` that the fork's handler calls,
   with every preview gate off but ExternalVolumes, as an `ate-api-server` started with `--preview=ExternalVolumes` does.
   A request without the `Ate-Preview-Allowed` header sees every gate off, as the fork's preview interceptor (`internal/preview/request.go`) makes it.
   The fake refuses a request that the fork refuses as invalid with the same code and field path.
   The request checks run before the fake changes any state or uses an injected fault;
   the update checks against the stored actor or policy run inside the update, as the fork's do.
   Go's internal rule keeps these packages from being imported,
   so `internal/fork/` and the `fork_*.go` files copy them declaration by declaration with the fork's page token and page size code,
   and `TestCopiesMatchTheFork` compares each copied declaration with the pinned fork's source.
   The fixture keeps no limits of its own on request fields.

2. Store outcomes.
   The fixture follows the fork's store checks for the resources it models.
   An actor update takes the name's lease, then checks its UID and version guards before looking up its target.
   `CreateActor` resolves the actor template before it looks for a duplicate name.
   For a tagged request with a valid template that has no external volume, an existing name returns `AlreadyExists` and a new name returns `Unimplemented`.
   The fork resolves and validates the tag before attempting to insert the actor.
   A missing actor template or egress policy parent is a failed precondition.
   A template can have an external volume (`"external_volume": true`).
   `CreateActor` from such a template refuses a request without the header with the fork's `InvalidArgument`, and refuses a tag with the fork's failed precondition, before it looks for a duplicate name.
   Such an actor gets the volume's name at create, as the fork's `initialExternalVolumes` (`cmd/ateapi/internal/controlapi/volumes.go`) gives it.
   The first resume that passes the actor's UID and version guards records the volume's `ExternalVolume` with one version step before it looks for a worker, as the fork's `ensureVolumesCreated` (`cmd/ateapi/internal/controlapi/workflow_resume.go`) does, so a resume that finds no worker still leaves the volume recorded.
   `UpdateActor` refuses a template change that changes the volumes, with the fork's message.
   `UpdateActor` refuses an actor that is being deleted.
   The handlers turn most of these outcomes into codes and messages with the fork's own error mappers,
   copied and compared in the same way from `cmd/ateapi/internal/controlapi` and `cmd/ateapi/internal/store`.
   The messages that the fork's handlers write inline, such as `Actor %s already exists`, `Actor %s is being deleted`
   and `EgressPolicy for actor %s not found`, are typed by hand with the fork's text, and `TestCopiesMatchTheFork` does not compare them.
   An `apierror` from any layer reaches the caller with its own code and message, as the fork's server interceptor returns it.

3. Calls and states.
   The RPCs that Legion's actor runtime, session owners and recovery tests use:
   `CreateActor`, `GetActor`, `ListActors`, `UpdateActor`, `SuspendActor`, `ResumeActor`, `RevertActor`, `DeleteActor`,
   `Create`, `Get`, `Update` and `DeleteActorEgressPolicy` for the singleton `default`,
   `ListWorkers`, `ListWorkerActorAssignments`, `DrainWorker` and `DeleteWorker`,
   with the actor states of `ateapi.proto` and the paging, placement and revert rules above.

Outside these three areas the fake claims no parity: other Control RPCs return `Unimplemented`, and it checks no caller's identity.
Inside them, six differences remain:

- Lifecycle, local-process, worker and injected-fault errors carry the fake's own messages, and no reply carries the fork's `x-server-elapsed-us` trailer.

- The fork caps each call at 10 minutes (`cmd/ateapi/internal/server/server.go`), and the fake has no cap, so a call that a `Hold` gate stops waits until the gate is released, the caller gives up or the fake stops.

- Lists sort names by byte order, while the fork's SQL `ORDER BY name` uses its database's collation, which can put a name that contains `-` in another place.

- A tagged `CreateActor` for a new name, from a template with no external volume, answers `Unimplemented`, where the fork creates the actor from the tag if it can resolve and use the tag.

- A tagged `CreateActor` for a name that holds an actor, from a template with no external volume, answers `AlreadyExists` without reading the tag.
  The fork resolves the tag first, and answers `FailedPrecondition` when the tag is missing, has no valid scope, is private to another atespace, is being deleted, has no complete snapshot, or comes from another template (`resolveTagSource`, `cmd/ateapi/internal/controlapi/actor.go`).

- A template has at most one external volume, named `volume`, and the fake keeps no ExternalVolume resource for it: the actor's `ExternalVolume` reference names its own UID.

## Build and dependencies

The fixture is a module of the root `go.work`, so Go and Bazel select one version of each dependency across it and the shipped modules.
The daemon module requires it for the tests of its Agent Substrate client, with the same fork replacement as the fixture's `go.mod`.
Bazel finds the Control stubs through `go_deps.from_file` on the root `go.work`, and an `archive_override` fetches the same Go module zip that the fixture's `go.mod` selects; the override's patch exports the fork files that `TestCopiesMatchTheFork` reads.
The descriptor pin test checks the generated schema linked by each build against the same fork cut.

`.dispatch/architecture/daemon-supervision.md` at the repository root is the note that lists this package.
