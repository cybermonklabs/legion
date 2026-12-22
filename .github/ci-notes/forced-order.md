# Notes for the forced-order targets

## The forced-order execution and time budget

Five targets of `packages/envoy/scripts/BUILD.bazel` run the forced-order proofs, which a test leg of `.github/workflows/ci.yaml` runs wherever a change reaches them ([graph selection](ci-job-targets.md#graph-selection-and-partitioning)): the three below run the envoy module's, and `forced_order_daemon_test` and `forced_order_intake_test` the daemon module's.
`forced_order_test` runs the refusal harness.
`forced_order_linked_test` runs the session consumer, naming protocol, listener and Legion intake tests against the nats-server version the workspace links.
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
Bazel builds the race-enabled executables with `odatrace` and the hooked server before it starts the test shards.
The runner lists the forced-order cases in each binary and assigns each case to one shard.
It runs cases in separate processes so each can install the broker's process-wide hook.

The linked target declares the Legion package's `all_files` so its tagged test source is an input even when the default Go configuration excludes it.
`forced_order_linked_go_srcs` also depends on `legion_test`, whose visibility admits the scripts package, to declare the tests' transitive Go sources and embedded files.
The rig opens its database through `storetest.Open`, using the Postgres server the target starts (`services = ["postgres"]`).
The service gives it `DISPATCH_TEST_DATABASE_URL` and waits until the server is ready before the tests run.
An absent database must not turn this proof into skipped tests.

`forced_order_intake_test` runs the daemon intake's four forced-order tests from `durable_names_forced_order_test.go` and `durable_names_reader_close_test.go`.
Each shard runs one pair of topology and collision order, including the fixed-name control and its fresh-name treatment.
The first shard also runs the other three cases.
Both files require `odatrace`, so `intake_test` does not compile them.
The target declares the intake package's `all_files`, and `forced_order_intake_go_srcs` depends on `intake_test`, whose visibility admits the scripts package.
Each test opens a database cloned from the package's migrated template (`testpg.ClonePool`), which skips where `LEGION_TEST_PG_DSN` is unset.
The target starts its own Postgres server, which gives it `LEGION_TEST_PG_DSN`.
The tests start in their package directory. Each shard gets its own Postgres server.
Bazel can reuse the compiled binaries without reusing any test result.

The Go timeout remains 10 minutes per process. Bazel's 900-second deadline includes service startup, test execution and cleanup, but not compilation of the binaries.
`internal/bus`, the longest package, took 175 to 197 s in four-CPU build Jobs, and 411 to 436 s at `main` in a Job of the same size; it took 409 s on the server the workspace then linked, v2.15.1, and 392 s on v2.15.3 in run 48123142241 (job 147684657931).
Two waits made most of that time, and both now end on the server's own fact.

- Each row's control read the re-created consumer for a whole 8-second window.
  It now stops once the consumer's own state, as its leader reports it, shows every message published delivered and acked, nothing pending and nothing awaiting an ack (`packages/envoy/internal/bus/forced_order_test.go#drained`).
  The consumer redelivers only from its pending set and delivers new messages only past its delivered sequence, so it then delivers nothing more.
  An info a member answers from the consumer's assignment alone, before it has made the consumer's Raft group, has every count and sequence at 0 and names no leader, and does not stop the read.
  The row then waits until the build's two clients have reconnected or been replaced, read from each NATS connection and its reconnect count taken before the restart (`forcedRig.restart`), which the window used to cover.

- A Raft group a server recovers at its start votes first when its 4 to 9 s election timeout runs out, and every row restarts each cluster twice.
  `forcedorder.Servers.Restart` now has each recovered group that knows no leader campaign from its least-ID peer, once a second until the stream's consumers are led (`packages/envoy/internal/testnats/testdata/hooked/zz_measure.go#MeasureCampaign`), as nats-server has a new group campaign.

CI's job service initialization, tool and cache setup, service checks and Bazel analysis are outside the test actions and share the leg's `timeout-minutes`, which `targets` writes from the leg's measured time and its tests' deadlines.

## The clusters' stores, and the room they need

On the linked server, v2.15.4, a cluster the rig starts keeps its members' JetStream stores under `/dev/shm` (`forcedorder.Start`, `testnats.StartClusterOnMemoryFilesystem`); a lone server, and a cluster on v2.10.29, keep theirs on the disk.
A Raft member syncs each term and vote to its store before it sends a vote request or grants a vote, so an election waits on that store's disk, and v2.15.4's new cluster needs every member's vote for its first meta leader.
A node under write-back can hold such an election past a row's deadline: in four-CPU build Jobs with a writer on the tests' disk, where a 64-byte synchronous-write probe took up to 15.6 s, `internal/bus`'s two restart rows failed 5 of 6 Jobs with the stores on the disk and 0 of 10 with them in memory.

The three packages' rows held at most 1.44 MB in `/dev/shm` at once, read every 200 ms over a whole run of `internal/bus`, `consumernames` and `cmd/listener`.
A build Job's container gets 64 MiB there with no size of its own, and a test leg runs on the runner itself, `ubuntu-24.04` or `ubuntu-24.04-arm` with no `container:`, where `/dev/shm` is the runner's.
