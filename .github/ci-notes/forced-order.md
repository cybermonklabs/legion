# Notes for the forced-order targets

## The forced-order execution and time budget

Four targets of `packages/envoy/scripts/BUILD.bazel` run the forced-order proofs, which a test leg of `.github/workflows/ci.yaml` runs wherever a change reaches them ([graph selection](ci-job-targets.md#graph-selection-and-partitioning)): the three below run the envoy module's, and `forced_order_daemon_test` the daemon module's.
`forced_order_test` runs the refusal harness.
`forced_order_linked_test` runs `forced-order.sh` on `./internal/testnats/hooktest/`, `./internal/bus/`, `./internal/forcedorder/`, `./consumernames/`, `./cmd/listener/`, `./internal/dispatch/legion/` and `./internal/topology/` against the nats-server version the workspace links, v2.15.4, which the clustered hub runs, in two shards (`shard_count = 2`).
The script deals that work over the shards forward and back (shard 1, 2, 2, 1, 1, 2, …): `internal/bus`'s tests one by one (`-spread`), and the other six packages whole, in that order.
Shard 1 runs the 1st, 4th, 5th, 8th, … tests of `internal/bus` with hooktest, `cmd/listener` and `internal/dispatch/legion`; shard 2 runs its 2nd, 3rd, 6th, 7th, … tests with `internal/forcedorder`, `consumernames` and `internal/topology`.
Each shard runs its own tests alone, in one `go test`, and fails when it did not run a test it holds or ran one it does not; before that `go test`, every shard checks that the shards' runs together run each listed test once.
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
`forced-order.sh` applies the server hooks and runs `go test -tags odatrace -race -run '^TestForcedOrder'`; a shard runs `-run` with its own tests' names instead.
It fails a package whose forced-order tests all skip.

The linked target declares the Legion package's `all_files` so its tagged test source is an input even when the default Go configuration excludes it.
`forced_order_linked_go_srcs` also depends on `legion_test`, whose visibility admits the scripts package, to declare the tests' transitive Go sources and embedded files.
The rig opens its database through `storetest.Open`, so it uses the test leg's Postgres service, with its pinned image, settings, shared memory and health check.
It reads `DISPATCH_TEST_DATABASE_URL`, which the shell test macro adds to the `env_inherit` of this external target (`bazel/go/services.bzl#JOB_URLS`).
The leg reads the service settings back and checks the connection ceiling before the tests run.
An absent database must not turn this proof into skipped tests.

`forced_order_test`, `forced_order_linked_test` and `forced_order_v2_10_29_test` set a 10-minute `GO_TEST_TIMEOUT`; `forced_order_daemon_test` sets none and takes `forced-order.sh`'s default, also 10 minutes.
Most of `internal/bus`'s rows, and two of `consumernames`', run on one copy, an R1 cluster and R3; the others run on one topology each.
In the linked target's own run of all seven packages as one shard, at e17571d3 in four four-CPU build Jobs with an empty Go cache, `internal/bus`, the longest package, took 234 to 297 s, the script's setup 172 to 232 s and the whole run 456 to 475 s (logs under `infra3149-busreading3-20261219T021727Z/` in the build bucket).
The setup is everything from the script's start to the first test: preparing and patching the hooked server, fetching modules, compiling and listing.
R5 counts the target's 900-second deadline as a guard, and 475 s is more than half of it, so the target now runs in the two shards above, of four packages each.
In its sharded run, in SHARDREADING, the setup took SHARDREADING s, `internal/bus`'s longer share SHARDREADING s, the longest other package SHARDREADING s, and a shard's whole run SHARDREADING s.
Earlier readings, before `internal/forcedorder` joined the run: 175 to 197 s in four-CPU build Jobs, and 411 to 436 s at `main` in a Job of the same size; it took 409 s on the server the workspace then linked, v2.15.1, and 392 s on v2.15.3 in run 48123142241 (job 147684657931).
Two waits made most of that time, and both now end on the server's own fact.

- Each row's control read the re-created consumer for a whole 8-second window.
  It now stops once the consumer's own state, as its leader reports it, shows every message published delivered and acked, nothing pending and nothing awaiting an ack (`packages/envoy/internal/bus/forced_order_test.go#drained`).
  The consumer redelivers only from its pending set and delivers new messages only past its delivered sequence, so it then delivers nothing more.
  An info a member answers from the consumer's assignment alone, before it has made the consumer's Raft group, has every count and sequence at 0 and names no leader, and does not stop the read.
  The row then waits until the build's two clients have reconnected or been replaced, read from each NATS connection and its reconnect count taken before the restart (`forcedRig.restart`), which the window used to cover.

- A Raft group a server recovers at its start votes first when its 4 to 9 s election timeout runs out, and every row restarts each cluster twice.
  `forcedorder.Servers.Restart` now has each recovered group that knows no leader campaign from its least-ID peer, once a second until the stream's consumers are led (`packages/envoy/internal/testnats/testdata/hooked/zz_measure.go#MeasureCampaign`), as nats-server has a new group campaign.

On an empty Go cache, in a four-CPU build Job, the four targets of that time took 461, 458, 179 and 33 s (linked, a v2.15.3 target since removed, v2.10.29 and the harness).
The three builds that run at once each compile the race standard library and the packages that do not import nats-server, since Go shares its cache between builds but not a compile under way: their builds ended at 334, 334 and 88 s, where one after another they ended at 200, 262 and 277 s.
A lock that made the builds take turns ended the slowest target at 395 s in one Job and at 570 s in another, as the linked build came first or last.
Each target's 900-second deadline (`deadline = 900`) stops its whole command, and each shard's its own: host Go compilation, test listing and package execution included.
R5 counts that deadline as a guard, so a correct run of a target or shard must take at most 450 s.
A target's package deadlines are not extra steps outside that 900-second bound: a setup of more than five minutes leaves Go less than its 10 minutes, so the deadline can end a hung run before Go prints its timeout dump.
The four forced-order targets, these three and the daemon's `forced_order_daemon_test`, and the linked target's two shards can overlap with each other and with the leg's other tests; none is exclusive.
Service initialization, tool and cache setup, the service checks and Bazel analysis are outside those actions and share the leg's `timeout-minutes`, which `targets` writes from the leg's measured time and its tests' deadlines.
