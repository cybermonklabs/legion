# Notes for the forced-order targets

## The forced-order execution and time budget

Four targets of `packages/envoy/scripts/BUILD.bazel` run the forced-order proofs, which a test leg of `.github/workflows/ci.yaml` runs in a merge group or train run wherever a change reaches them; a pull request's run leaves them out, as their timeout is long ([graph selection](ci-job-targets.md#graph-selection-and-partitioning)): the three below run the envoy module's, and `forced_order_intake_test` the daemon module's.
`forced_order_test` runs the refusal harness.
`forced_order_linked_test` runs `forced-order-run.sh` on the tests of `./internal/bus/`, `./consumernames/`, `./cmd/listener/`, `./internal/dispatch/legion/`, `./internal/session/` and `./internal/store/`, which `forced_order_linked_binaries` builds in advance against the nats-server version the workspace links, v2.15.4, which the clustered hub runs; each test runs in its own process.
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
`forced_order_linked_binaries` applies the server hooks with `forced-order.sh` and builds each package's tests with `-tags odatrace -race`; `forced-order-run.sh` runs their `^TestForcedOrder` tests.
It fails a package whose forced-order tests all skip.

The linked target declares the Legion package's `all_files` so its tagged test source is an input even when the default Go configuration excludes it.
`forced_order_linked_go_srcs` also depends on `legion_test`, whose visibility admits the scripts package, to declare the tests' transitive Go sources and embedded files.
The rig opens its database through `storetest.Open`, using the Postgres server the target starts (`services = ["postgres"]`).
The service gives it `DISPATCH_TEST_DATABASE_URL` and waits until the server is ready before the tests run.
An absent database must not turn this proof into skipped tests.

`forced_order_intake_test` runs `forced-order-run.sh` on the daemon intake's tests, which `forced_order_intake_binaries` builds in advance: its four forced-order tests, `TestForcedOrderAMissingCurrentIsMadeAgainOutOfReachOfItsPredecessorsLateWrite` and `TestForcedOrderACreateNobodyAnsweredIsRetiredAndNeverSelected` in `durable_names_forced_order_test.go`, and the two `TestForcedOrderARepositoriesChange…` tests in `durable_names_reader_close_test.go`.
Both files require `odatrace`, so `intake_test` does not compile them.
The target declares the intake package's `all_files`, and `forced_order_intake_go_srcs` depends on `intake_test`, whose visibility admits the scripts package.
Each test opens a database cloned from the package's migrated template (`testpg.ClonePool`); where `LEGION_TEST_PG_DSN` is unset it fails on GitHub Actions and skips elsewhere.
The target starts its own Postgres server, which gives it `LEGION_TEST_PG_DSN`.
Each test runs in a process of its own.

Both targets build their tests in the sandbox on a copy of their declared sources, with the declared Go SDK and module proxy and Go caches of their own; the tests run the built binaries with jq.

Each Go test of the four targets runs under a 10-minute timeout: its `GO_TEST_TIMEOUT`, or the script's default.
The rows that call `forEachTopology` in `internal/bus`, and the held-write rows of `consumernames` that loop over `forcedorder.Topologies`, run on one copy, an R1 cluster and R3; the held-write collision rows among them restart their clusters.
In each collision row of `internal/bus`:

- The row's control reads the re-created consumer in a loop that starts no fetch past `forcedWindow`, and stops sooner once the consumer's own state, as its leader reports it, shows every message published delivered and acked, nothing pending and nothing awaiting an ack (`packages/envoy/internal/bus/forced_order_test.go#drained`).
  The consumer redelivers only from its pending set and delivers new messages only past its delivered sequence, so it then delivers nothing more.
  An info a member answers from the consumer's assignment alone, before it has made the consumer's Raft group, has every count and sequence at 0 and names no leader, and does not stop the read.
  The row then waits until the build's two clients have reconnected or been replaced, read from each NATS connection and its reconnect count taken before the restart (`forcedRig.restart`).

- A Raft group a server recovers at its start votes first when its 4 to 9 s election timeout runs out, and the row restarts each cluster.
  `forcedorder.Servers.Restart` has each recovered group that knows no leader campaign from its least-ID peer, once a second until the stream's consumers are led (`packages/envoy/internal/testnats/testdata/hooked/zz_measure.go#MeasureCampaign`), as nats-server has a new group campaign.

Bazel keeps a 900-second deadline for each target.
The linked and intake targets build their tests in an action of their own (`forced_order_binaries`), so compilation is outside their deadline; the harness and the v2.10.29 target compile inside theirs, where a build of more than five minutes leaves Go less than its 10 minutes, so Bazel can end a hung run before Go prints its timeout dump.
The four forced-order targets can overlap with each other and with the leg's other tests; none is exclusive.
The linked and intake targets' deadlines include their Postgres service startup and cleanup.
CI's job service initialization, tool and cache setup, service checks and Bazel analysis are outside the test actions and share the leg's `timeout-minutes`, which `targets` writes from the leg's measured time and its tests' deadlines.

## The clusters' stores, and the room they need

On the linked server, v2.15.4, a cluster the rig starts keeps its members' JetStream stores under `/dev/shm` (`forcedorder.Start`, `testnats.StartClusterOnMemoryFilesystem`); a lone server, and a cluster on v2.10.29, keep theirs on the disk.
The rows that hold a replicated write's stores (`testnats.Cluster.HoldRace`, `testnats.Cluster.HoldStores`) start theirs there too (`testnats.StartClusterOnMemoryFilesystem`).
A Raft member syncs each term and vote to its store before it sends a vote request or grants a vote, so an election waits on that store's disk, and v2.15.4's new cluster needs every member's vote for its first meta leader.
A node under write-back can hold such an election past a row's deadline: in four-CPU build Jobs with a writer on the tests' disk, where a 64-byte synchronous-write probe took up to 15.6 s, `internal/bus`'s two restart rows failed 5 of 6 Jobs with the stores on the disk and 0 of 10 with them in memory.

The three packages' rows held at most 1.44 MB in `/dev/shm` at once, read every 200 ms over a whole run of `internal/bus`, `consumernames` and `cmd/listener`.
The rows that race a replicated write held at most 74 KiB there each, and one package's rows at most 103 KiB, read the same way (`du -sk /dev/shm`, which counted a sparse file's whole size in that pod, so a reading is an upper bound).
A start on a memory filesystem requires 16 MiB free there (`testnats.memoryStoreRoom`) and fails by name, naming the bytes free, with less: a full `/dev/shm` would otherwise fail JetStream's store writes and leave the start to wait out the test's give-up.
A build Job's container gets 64 MiB there with no size of its own, and a test leg runs on the runner itself, `ubuntu-24.04` or `ubuntu-24.04-arm` with no `container:`, where `/dev/shm` is the runner's.
