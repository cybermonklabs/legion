# Notes for the forced-order targets

## The forced-order execution and time budget

Five targets of `packages/envoy/scripts/BUILD.bazel` run the forced-order proofs, which a test leg of `.github/workflows/ci.yaml` runs wherever a change reaches them ([graph selection](ci-job-targets.md#graph-selection-and-partitioning)): the three below run the envoy module's, and `forced_order_daemon_test` and `forced_order_intake_test` the daemon module's.
`forced_order_test` runs the refusal harness.
`forced_order_linked_test` runs `forced-order.sh` on `./internal/testnats/hooktest/`, `./internal/bus/`, `./internal/forcedorder/`, `./consumernames/`, `./cmd/listener/`, `./internal/dispatch/legion/` and `./internal/topology/` against the nats-server version the workspace links, v2.15.4, which the clustered hub runs.
`forced_order_v2_10_29_test` runs hooktest and `./consumernames/` against v2.10.29.
That server writes a consumer's state file in place, so a read during the write can find the file empty or cut short.
Every reader of the file in these runs reads it again until it is whole (`testnats.AwaitConsumerStored`, `forcedorder.StoredState` and hooktest's `state`), so the target runs beside the others: a busy machine only makes such a reader read again.
The session consumers and the listener refuse 2.10.29, so the v2.10.29 target runs neither `internal/bus` nor listener.

The linked target is the runner for the three tests in `internal/dispatch/legion/forced_order_quiet_test.go`:

- `TestForcedOrderQuietWaitsForAStoredMessageTheDurableHasNotCounted`.
- `TestForcedOrderJudgedOrWaitingWaitsForAStoredMessageTheDurableHasNotCounted`.
- `TestForcedOrderTheWindowOfAProjectPastTheCapWaitsForItsLastMessages`.

They hold `stream.signal` after a publish is acknowledged and before the intake's durable counts the message.
They check that neither `quiet`, `judgedOrWaiting` nor the window read of `TestAProjectPastTheCapDuringAGoodReadThatGoesQuietIsReadWithinTheMinute` reports completion while that signal is held, then release it and check the settled cursor and phase.
The file requires `odatrace`; an ordinary `legion_test` run does not execute these tests.
`forced-order.sh` applies the server hooks and runs `go test -tags odatrace -race -run '^TestForcedOrder'`.
It fails a package whose forced-order tests all skip.

The linked target declares the Legion package's `all_files` so its tagged test source is an input even when the default Go configuration excludes it.
`forced_order_linked_go_srcs` also depends on `legion_test`, whose visibility admits the scripts package, to declare the tests' transitive Go sources and embedded files.
The rig opens its database through `storetest.Open`, using the Postgres server the target starts (`services = ["postgres"]`).
The service gives it `DISPATCH_TEST_DATABASE_URL` and waits until the server is ready before the tests run.
An absent database must not turn this proof into skipped tests.

`forced_order_intake_test` runs `forced-order.sh -C packages/daemon ./internal/intake/`: the daemon intake's four forced-order tests, `TestForcedOrderAMissingCurrentIsMadeAgainOutOfReachOfItsPredecessorsLateWrite` and `TestForcedOrderACreateNobodyAnsweredIsRetiredAndNeverSelected` in `durable_names_forced_order_test.go`, and the two `TestForcedOrderARepositoriesChange…` tests in `durable_names_reader_close_test.go`.
Both files require `odatrace`, so `intake_test` does not compile them.
The target declares the intake package's `all_files`, and `forced_order_intake_go_srcs` depends on `intake_test`, whose visibility admits the scripts package.
Each test opens a database cloned from the package's migrated template (`testpg.ClonePool`), which skips where `LEGION_TEST_PG_DSN` is unset.
The target starts its own Postgres server, which gives it `LEGION_TEST_PG_DSN`.
It is a run of its own, so `internal/testnats` keeps the daemon run's 10-minute package deadline to itself.

Both targets run in the sandbox on a copy of their declared sources.
They use the declared Go SDK, jq and module proxy, with Go caches of their own.

Each of the five targets runs go test under a 10-minute timeout: its `GO_TEST_TIMEOUT`, or the script's default.
Under the target's 900 s deadline, forced-order.sh holds each test binary's timeout to what the deadline leaves at that binary's own start, less 60 s for a goroutine dump, so a hung test prints every goroutine's stack before the deadline's TERM, which prints nothing; this holds for every package of a target, also one that starts once another's slot frees.
Every row of `internal/bus` and `consumernames` runs on one copy, an R1 cluster and R3.
`internal/bus`, the longest package, took 175 to 197 s in four-CPU build Jobs, and 411 to 436 s at `main` in a Job of the same size; it took 409 s on the server the workspace then linked, v2.15.1, and 392 s on v2.15.3 in run 48123142241 (job 147684657931).
Two waits made most of that time, and both now end on the server's own fact.

- Each row's control read the re-created consumer for a whole 8-second window.
  It now stops once the consumer's own state, as its leader reports it, shows every message published delivered and acked, nothing pending and nothing awaiting an ack (`packages/envoy/internal/bus/forced_order_test.go#drained`).
  The consumer redelivers only from its pending set and delivers new messages only past its delivered sequence, so it then delivers nothing more.
  An info a member answers from the consumer's assignment alone, before it has made the consumer's Raft group, has every count and sequence at 0 and names no leader, and does not stop the read.
  The row then waits until the build's two clients have reconnected or been replaced, read from each NATS connection and its reconnect count taken before the restart (`forcedRig.restart`), which the window used to cover.

- A Raft group a server recovers at its start votes first when its 4 to 9 s election timeout runs out, and every row restarts each cluster twice.
  `forcedorder.Servers.Restart` now has each recovered group that knows no leader campaign from its least-ID peer, once a second until the stream's consumers are led (`packages/envoy/internal/testnats/testdata/hooked/zz_measure.go#MeasureCampaign`), as nats-server has a new group campaign.

With `internal/forcedorder` in `forced_order_linked_test`, CI's train run 50479729188 (2026-12-19) read the target at 390.1 s: `internal/bus` took 225.3 s and started 163 to 165 s in, once the script had prepared and patched the hooked server, compiled and listed, and `internal/topology`, the last package to start, started 236 to 238 s in, so a 10-minute timeout from each package's start would end by about 838 s, inside the 900-second deadline.

On an empty Go cache, in a four-CPU build Job, the four targets of that time took 461, 458, 179 and 33 s (linked, a v2.15.3 target since removed, v2.10.29 and the harness).
The three builds that run at once each compile the race standard library and the packages that do not import nats-server, since Go shares its cache between builds but not a compile under way: their builds ended at 334, 334 and 88 s, where one after another they ended at 200, 262 and 277 s.
A lock that made the builds take turns ended the slowest target at 395 s in one Job and at 570 s in another, as the linked build came first or last.
Bazel keeps a 900-second timeout for each complete target, including Go compilation, test listing and package execution inside that target.
A target's package deadlines are not extra steps outside that 900-second bound: each binary's timeout is held inside what the bound leaves at its start, so Go prints its timeout dump before Bazel ends a hung run, and a binary that starts with 60 s or less left fails at once.
The five forced-order targets, these three and the daemon's `forced_order_daemon_test` and `forced_order_intake_test`, can overlap with each other and with the leg's other tests; none is exclusive.
The linked and intake targets' deadlines include their Postgres service startup and cleanup.
CI's job service initialization, tool and cache setup, service checks and Bazel analysis are outside the test actions and share the leg's `timeout-minutes`, which `targets` writes from the leg's measured time and its tests' deadlines.

The deadline rule: each target that runs `forced-order.sh` keeps its slowest run within half of its Bazel timeout, the `long` class's 900 s, in a measurement of ten uncached runs that runs it beside the targets the merge group's leg runs with it.
A forced-order target's run includes its own `-race` build; a fault target's build action is warm, and the action's cold time is measured beside it.
Where a target's slowest run takes more, it is split by case before it takes a longer timeout class, since a target that fails in a merge group holds every merge-queue group behind it.
The measurement at commit `75d33a60` ran ten uncached `bazel test --config=ci` invocations in four-CPU builds Jobs, each holding one lane's targets once, as a merge group's leg holds them: arm64 (class `build-arm-spot`, run 20261221T221250Z-75d33a6073e4-6605) ran both fault targets, `forced_order_test`, `forced_order_linked_test` and `forced_order_v2_10_29_test`, and amd64 (class `build-nosandbox-spot`, run 20261221T221319Z-75d33a6073e4-e20b) ran `forced_order_daemon_test` and `forced_order_intake_test`.
The slowest runs took 398.3 s (`forced_order_intake_test`), 368.6 s (`forced_order_linked_test`), 263.0 s (`lastseqfault_test`), 205.8 s (`lastseqfault_listener_test`), 151.3 s (`forced_order_v2_10_29_test`), 74.8 s (`forced_order_daemon_test`) and 70.1 s (`forced_order_test`).
The slowest runs of `forced_order_linked_test` and `forced_order_intake_test` were their first, whose `-race` build started from a cold cache; the fault targets' build action took 167 s cold, outside their tests' time.
Those two targets now build in the sandbox with Go caches of their own, so each of their runs builds as that first run did.

## The LoadLastSeq fault targets

`lastseqfault_test` and `lastseqfault_listener_test` run `forced-order.sh -binaries <dir> -tests TestLastSeqFault` on `./internal/lastseqfault/` and `./cmd/listener/`: Envoy's writes that expect an empty subject, through nats-server 2.15.4's `LoadLastSeq` fault (nats-io/nats-server#9072).
Each package's test binary is built once, without the race detector and offline from `@go_module_proxy`, by an action Bazel caches (`hooked_test_binaries`, `packages/envoy/scripts/hooked_binaries.bzl`, which runs `forced-order.sh -build-only`), so a target's deadline holds its tests and not the build; the action builds again only when a file it declares changes.
They run in the checkout, since each report names the checkout's `HEAD` as its commit: so they keep `no-sandbox`, and the `external` tag it gives them (`test_tags` in `bazel/sh/defs.bzl`), with their `long` timeout, keeps them off a pull request's run ([the pull-request selection](ci-job-targets.md#the-pull-request-selection)); Bazel takes no external test's result from its cache, so every merge group runs them, one target per package so the group runs them side by side.
They also carry `merge-group-placement`, which no route's selection reads.
A case's vocabulary, its expectations and the judge build without the `odatrace` tag, so their unit tests run in `internal/lastseqfault`'s own `go_test` on each pull request that reaches it; only the cases need the hooked server.
They build without the race detector: each fault lands at a point of the trial's sequence, a hold at the second writer's publish or a one-time failure at a hook point, and the record is read once, at a fixed point after the fault cleared, so no outcome rests on timing, and the detector only slows the run.
Each trial is judged against the outcome declared for it, a control's in its case (`lastseqfault.Case.Expect`) and harm of Envoy's code in `internal/lastseqfault/asks`, so a target is red where an outcome moves, either way, where a declared harm rests on no answered ask or, in a row a service writes, on a hub rule that does not hold that service on a listed patched build, and where any harm is declared once the run's own nats-server is a listed patched build or at or above a release with the fix.
The cases make a block unreadable by its mode, which root ignores; the legs run their steps as the runner's own user, not root, and `LASTSEQFAULT_REQUIRE=1` makes a skip fail, so a run as root fails rather than passing with nothing run.

Every read an outcome rests on is fixed by the trial's sequence or by a wait on the members' stores, never by time:

- The second writer's reads before its write, which the trial races: A4's claim reads the role from the stream's leader (`ReadClaimFromLeader`), and A1 to A3's listener reads are `STREAM.MSG.GET` and `STREAM.INFO`, which the leader answers (`internal/bus/stored.go`).
  The faulted read is armed on every member, so it meets the second writer's read whichever member serves it.

- Every read after the fault: `clear` waits until every member's own store holds the stream's last write (`testnats.Cluster.AwaitStreamStored`, from each member's `Jsz`), not only until each copy is current in the leader's Raft log.
  So `stored`, A4's read of the claim through each session's registry (a direct get, which any copy answers), A4's Gate (`store.Registry.RenewRoleClaims`, which reads the claim the same way) and A1 to A3's walks after the fault read the same on every copy.

- Two holders acting: A4's sessions act as the holder on their claims' answers until the first session's renewal (`Case.Bound`), so where both were told their claims landed, the outcome records two holders from the two answers (`heldOnAnswers`).
  A read of the claim while the fault holds is answered by whichever copy the read reaches, the leader among them, so no such read decides it.

## The clusters' stores, and the room they need

On the linked server, v2.15.4, a cluster the rig starts keeps its members' JetStream stores under `/dev/shm` (`forcedorder.Start`, `testnats.StartClusterOnMemoryFilesystem`); a lone server, and a cluster on v2.10.29, keep theirs on the disk.
A Raft member syncs each term and vote to its store before it sends a vote request or grants a vote, so an election waits on that store's disk, and v2.15.4's new cluster needs every member's vote for its first meta leader.
A node under write-back can hold such an election past a row's deadline: in four-CPU build Jobs with a writer on the tests' disk, where a 64-byte synchronous-write probe took up to 15.6 s, `internal/bus`'s two restart rows failed 5 of 6 Jobs with the stores on the disk and 0 of 10 with them in memory.

The three packages' rows held at most 1.44 MB in `/dev/shm` at once, read every 200 ms over a whole run of `internal/bus`, `consumernames` and `cmd/listener`.
A build Job's container gets 64 MiB there with no size of its own, and a test leg runs on the runner itself, `ubuntu-24.04` or `ubuntu-24.04-arm` with no `container:`, where `/dev/shm` is the runner's.
