# Notes for the forced-order targets

## The forced-order execution and time budget

Six targets of `packages/envoy/scripts/BUILD.bazel` run the forced-order proofs, which a test leg of `.github/workflows/ci.yaml` runs wherever a change reaches them ([graph selection](ci-job-targets.md#graph-selection-and-partitioning)): the four below run the envoy module's, and `forced_order_daemon_test` and `forced_order_daemon_v2_15_3_test` the daemon module's.
`forced_order_test` runs the refusal harness.
`forced_order_linked_test` runs `forced-order.sh` on `./internal/testnats/hooktest/`, `./internal/bus/`, `./consumernames/`, `./cmd/listener/`, `./internal/dispatch/legion/` and `./internal/topology/` against the nats-server version the workspace links.
`forced_order_v2_15_3_test` runs hooktest, `./internal/bus/`, `./consumernames/` and listener against v2.15.3.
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
The rig opens its database through `storetest.Open`, on the PostgreSQL server the linked target's `services` start (`//bazel/postgres:server`, `bazel/go/services.bzl`), which gives it `DISPATCH_TEST_DATABASE_URL`; the target reads no job's server.
An absent database must not turn this proof into skipped tests.

Each of the four targets sets a 10-minute `GO_TEST_TIMEOUT`.
Every row of `internal/bus` and `consumernames` runs on one copy, an R1 cluster and R3.
`internal/bus`, the longest package, took 175 to 197 s in four-CPU build Jobs, and 411 to 436 s at `main` in a Job of the same size; it took 409 s on the linked server and 392 s on v2.15.3 in run 48123142241 (job 147684657931).
Two waits made most of that time, and both now end on the server's own fact.

- Each row's control read the re-created consumer for a whole 8-second window.
  It now stops once the consumer's own state, as its leader reports it, shows every message published delivered and acked, nothing pending and nothing awaiting an ack (`packages/envoy/internal/bus/forced_order_test.go#drained`).
  The consumer redelivers only from its pending set and delivers new messages only past its delivered sequence, so it then delivers nothing more.
  An info a member answers from the consumer's assignment alone, before it has made the consumer's Raft group, has every count and sequence at 0 and names no leader, and does not stop the read.
  The row then waits until the build's two clients have reconnected or been replaced, read from each NATS connection and its reconnect count taken before the restart (`forcedRig.restart`), which the window used to cover.

- A Raft group a server recovers at its start votes first when its 4 to 9 s election timeout runs out, and every row restarts each cluster twice.
  `forcedorder.Servers.Restart` now has each recovered group that knows no leader campaign from its least-ID peer, once a second until the stream's consumers are led (`packages/envoy/internal/testnats/testdata/hooked/zz_measure.go#MeasureCampaign`), as nats-server has a new group campaign.

On an empty Go cache, in a four-CPU build Job, the four took 461, 458, 179 and 33 s (linked, v2.15.3, v2.10.29 and the harness).
The three builds that run at once each compile the race standard library and the packages that do not import nats-server, since Go shares its cache between builds but not a compile under way: their builds ended at 334, 334 and 88 s, where one after another they ended at 200, 262 and 277 s.
A lock that made the builds take turns ended the slowest target at 395 s in one Job and at 570 s in another, as the linked build came first or last.
Each target's go starts from an empty build cache of its own, so every run of a target compiles all of this.
Each target's deadline (packages/envoy/scripts/BUILD.bazel) bounds the complete target, including Go compilation, test listing and package execution inside it.
A target's package deadlines are not extra steps outside that bound: a build that takes most of it leaves Go less than its 10 minutes, so Bazel can end a hung run before Go prints its timeout dump.
The six forced-order targets can overlap with each other and with the leg's other tests; none is exclusive.
Service initialization, tool and cache setup, the service checks and Bazel analysis are outside those actions and share the leg's `timeout-minutes`, which `targets` writes from the leg's measured time and its tests' deadlines.

## What a forced-order target reads

Each of the six targets is a `tool_harness_test` with the declared Go SDK (`tools = ["go"]`, `bazel/tools/defs.bzl`): `bazel/sh/harness.sh` copies the target's declared files into a tree of real files under `$TEST_TMPDIR` and runs `forced-order.sh` (or the refusal harness) there.
go reads modules from the go tool's module tree alone (`@go_module_proxy`, `bazel/go/module_proxy.bzl`): the modules `go.work` and its modules' `go.sum` files name, and the 2.15.3 and 2.10.29 releases with their requirements (`bazel/tools/nats-server-modules`), so `go mod download` of a hooked release reads that tree and no network.
The 2.15.3 runs build the workspace with requirements above its own (four modules, as `forced-order.sh`'s header says), so go loads 11 go.mod files no download of the workspace reads; `MODULE.bazel`'s `raised` entry for nats-server v2.15.3 puts every go.mod that build loads in the tree. The 2.10.29 run's build loads none the tree lacks, so it has no entry.
go's caches are the test's own: its build cache starts from the shared one Bazel builds (`@go_build_cache`, `bazel/go/build_cache.bzl`), which holds no race build, and its module cache is in the test's own `/tmp` or `$TEST_TMPDIR`, so no run reads a runner's Go cache.
A source file a target does not declare is not in its copy, so a build that needs one fails rather than read the checkout.
The race builds compile their C with the runner's gcc, and the script runs the runner's `patch` and `jq`, whose bytes `LEGION_RUNNER_TOOLS` holds.
So the targets run in the sandbox, with the network blocked, and Bazel reuses each result until one of its inputs changes.
