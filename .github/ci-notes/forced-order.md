# Notes for the forced-order targets

## The forced-order execution and time budget

Four targets of `packages/envoy/scripts/BUILD.bazel` run the forced-order proofs, which a test leg of `.github/workflows/ci.yaml` runs wherever a change reaches them ([graph selection](ci-job-targets.md#graph-selection-and-partitioning)): the three below run the envoy module's, and `forced_order_intake_test` the daemon module's.
`forced_order_test` runs the refusal harness.
`forced_order_linked_test` builds and runs the forced-order tests in `./internal/bus`, `./consumernames`, `./cmd/listener`, `./cmd/dispatch`, `./internal/dispatch/delivery` and `./internal/dispatch/legion` against the hooked nats-server version the workspace links.
`forced_order_v2_10_29_test` runs `./consumernames` and `./internal/dispatch/delivery` against v2.10.29.
That server writes a consumer's state file in place, so a read during the write can find the file empty or cut short.
Every reader of the file in these runs reads it again until it is whole (`testnats.AwaitConsumerStored`, `forcedorder.StoredState` and hooktest's `state`), so the target runs beside the others: a busy machine only makes such a reader read again.
The session consumers and the listener refuse 2.10.29, so the v2.10.29 target runs neither `internal/bus` nor listener.

Both targets run `./internal/dispatch/delivery/`, Dispatch's held durables.
`TestForcedOrderAPredecessorsHeldWriteReachesNoSuccessor` (`fresh_names_forced_order_test.go`, which requires `odatrace`) holds a deleted consumer's late state write and checks that the generation a fresh take-over creates after it does not take that write; its control, a same-name re-creation across the same hold, must take it.
The package's other `TestForcedOrder…` rows of the fresh take-over (`fresh_names_test.go`) run in both targets too.
Both targets declare the package's `all_files` and take `delivery_test` for its compiled Go inputs.
Its rig opens Postgres through `DISPATCH_TEST_DATABASE_URL`, as the Legion package's does (below).

The linked target is the runner for the three tests in `internal/dispatch/legion/forced_order_quiet_test.go`:

- `TestForcedOrderQuietWaitsForAStoredMessageTheDurableHasNotCounted`.
- `TestForcedOrderJudgedOrWaitingWaitsForAStoredMessageTheDurableHasNotCounted`.
- `TestForcedOrderTheWindowOfAProjectPastTheCapWaitsForItsLastMessages`.

They hold `stream.signal` after a publish is acknowledged and before the intake's durable counts the message.
They check that neither `quiet`, `judgedOrWaiting` nor the window read of `TestAProjectPastTheCapDuringAGoodReadThatGoesQuietIsReadWithinTheMinute` reports completion while that signal is held, then release it and check the settled cursor and phase.
These tests require `odatrace`; the ordinary Go test targets do not execute them.
The linked target uses `forced-order.sh` to compile race-test binaries with the server hooks and `odatrace`. `forced-order-run.sh` lists the `TestForcedOrder` tests, assigns each to one shard, and fails if a scheduled test does not pass.

The Dispatch test `TestForcedOrderCIPurgeRecordsTheStoredCopyBeforeItsConsumerCountsIt` holds the same `stream.signal` checkpoint. It requires the purge to record the gap for the stored copy even though the consumer has not counted it yet.

The linked target declares both packages' `all_files` so their tagged tests are inputs even when the default Go configuration excludes them.
`forced_order_linked_go_srcs` takes their Go test targets to declare transitive Go sources and embedded files.
The tests open their databases through `storetest.Open`, using the Postgres server the target starts (`services = ["postgres"]`).
The service gives it `DISPATCH_TEST_DATABASE_URL` and waits until the server is ready before the tests run.
An absent database must not turn this proof into skipped tests.

`forced_order_intake_test` runs `forced-order.sh -C packages/daemon ./internal/intake/`: the daemon intake's four forced-order tests, `TestForcedOrderAMissingCurrentIsMadeAgainOutOfReachOfItsPredecessorsLateWrite` and `TestForcedOrderACreateNobodyAnsweredIsRetiredAndNeverSelected` in `durable_names_forced_order_test.go`, and the two `TestForcedOrderARepositoriesChange…` tests in `durable_names_reader_close_test.go`.
Both files require `odatrace`, so `intake_test` does not compile them.
The target declares the intake package's `all_files`, and `forced_order_intake_go_srcs` depends on `intake_test`, whose visibility admits the scripts package.
Each test opens a database cloned from the package's migrated template (`testpg.ClonePool`), which skips where `LEGION_TEST_PG_DSN` is unset.
The target starts its own Postgres server, which gives it `LEGION_TEST_PG_DSN`.

Both targets run in the sandbox on a copy of their declared sources.
They use the declared Go SDK, jq and module proxy, with Go caches of their own.

Each of the four targets runs go test under a 10-minute timeout: its `GO_TEST_TIMEOUT`, or the script's default.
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
A target's package deadlines are not extra steps outside that 900-second bound: a build of more than five minutes leaves Go less than its 10 minutes, so Bazel can end a hung run before Go prints its timeout dump.
The four forced-order targets, these three and the daemon's `forced_order_intake_test`, can overlap with each other and with the leg's other tests; none is exclusive.
The linked and intake targets' deadlines include their Postgres service startup and cleanup.
CI's job service initialization, tool and cache setup, service checks and Bazel analysis are outside the test actions and share the leg's `timeout-minutes`, which `targets` writes from the leg's measured time and its tests' deadlines.

## The clusters' stores, and the room they need

On the linked server, v2.15.4, a cluster the rig starts keeps its members' JetStream stores under `/dev/shm` (`forcedorder.Start`, `testnats.StartClusterOnMemoryFilesystem`); a lone server, and a cluster on v2.10.29, keep theirs on the disk.
A Raft member syncs each term and vote to its store before it sends a vote request or grants a vote, so an election waits on that store's disk, and v2.15.4's new cluster needs every member's vote for its first meta leader.
A node under write-back can hold such an election past a row's deadline: in four-CPU build Jobs with a writer on the tests' disk, where a 64-byte synchronous-write probe took up to 15.6 s, `internal/bus`'s two restart rows failed 5 of 6 Jobs with the stores on the disk and 0 of 10 with them in memory.

The three packages' rows held at most 1.44 MB in `/dev/shm` at once, read every 200 ms over a whole run of `internal/bus`, `consumernames` and `cmd/listener`.
A build Job's container gets 64 MiB there with no size of its own, and a test leg runs on the runner itself, `ubuntu-24.04` or `ubuntu-24.04-arm` with no `container:`, where `/dev/shm` is the runner's.
