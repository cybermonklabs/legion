# Notes for the forced-order targets

## The forced-order execution and time budget

Five targets of `packages/envoy/scripts/BUILD.bazel` run the forced-order proofs, which a test leg of `.github/workflows/ci.yaml` runs wherever a change reaches them ([graph selection](ci-job-targets.md#graph-selection-and-partitioning)): the four below run the envoy module's, and `forced_order_daemon_test` the daemon module's.
`forced_order_test` runs the refusal harness.
`forced_order_linked_bus_test` and `forced_order_linked_test` run `forced-order.sh` against the nats-server version the workspace links, v2.15.4, which the clustered hub runs.
`forced_order_linked_bus_test` runs it on `./internal/bus/` alone.
`forced_order_linked_test` runs it on `./internal/testnats/hooktest/`, `./internal/forcedorder/`, `./consumernames/`, `./cmd/listener/`, `./internal/dispatch/legion/` and `./internal/topology/`.
Each of the two reserves the leg's four CPUs (`cpu:4`), so Bazel never runs them at once ([the deadline and the CPUs](#the-deadline-and-the-cpus)).
`forced_order_v2_10_29_test` runs hooktest and `./consumernames/` against v2.10.29.
That server writes a consumer's state file in place, so a read during the write can find the file empty or cut short.
Every reader of the file in these runs reads it again until it is whole (`testnats.AwaitConsumerStored`, `forcedorder.StoredState` and hooktest's `state`), so the target reserves one CPU and may run beside the others: a busy machine only makes such a reader read again.
The session consumers and the listener refuse 2.10.29, so the v2.10.29 target runs neither `internal/bus` nor listener.

`forced_order_linked_test` is the runner for the three tests in `internal/dispatch/legion/forced_order_quiet_test.go`:

- `TestForcedOrderQuietWaitsForAStoredMessageTheDurableHasNotCounted`.
- `TestForcedOrderJudgedOrWaitingWaitsForAStoredMessageTheDurableHasNotCounted`.
- `TestForcedOrderTheWindowOfAProjectPastTheCapWaitsForItsLastMessages`.

They hold `stream.signal` after a publish is acknowledged and before the intake's durable counts the message.
They check that neither `quiet`, `judgedOrWaiting` nor the window read of `TestAProjectPastTheCapDuringAGoodReadThatGoesQuietIsReadWithinTheMinute` reports completion while that signal is held, then release it and check the settled cursor and phase.
The file requires `odatrace`; an ordinary `legion_test` run does not execute these tests.
`forced-order.sh` applies the server hooks and runs `go test -tags odatrace -race -run '^TestForcedOrder'`.
It fails a package whose forced-order tests all skip.

`forced_order_linked_test` declares the Legion package's `all_files` so its tagged test source is an input even when the default Go configuration excludes it.
`forced_order_linked_go_srcs` also depends on `legion_test`, whose visibility admits the scripts package, to declare the tests' transitive Go sources and embedded files.
The rig opens its database through `storetest.Open`, so it uses the test leg's Postgres service, with its pinned image, settings, shared memory and health check.
It reads `DISPATCH_TEST_DATABASE_URL`, which the shell test macro adds to the `env_inherit` of this external target (`bazel/go/services.bzl#JOB_URLS`).
The leg reads the service settings back and checks the connection ceiling before the tests run.
An absent database must not turn this proof into skipped tests.

`forced_order_test`, `forced_order_linked_bus_test`, `forced_order_linked_test` and `forced_order_v2_10_29_test` set a 10-minute `GO_TEST_TIMEOUT`; `forced_order_daemon_test` sets none and takes `forced-order.sh`'s default, also 10 minutes.
Most of `internal/bus`'s rows, and two of `consumernames`', run on one copy, an R1 cluster and R3; the others run on one topology each.
In one target's run of all seven packages, at e17571d3 in four four-CPU build Jobs with an empty Go cache, `internal/bus`, the longest package, took 234 to 297 s, the script's setup 172 to 232 s and the whole run 456 to 475 s (logs under `infra3149-busreading3-20261219T021727Z/` in the build bucket).
The setup is everything from the script's start to the first test: preparing and patching the hooked server, fetching modules, compiling and listing.
R5 counts that target's 900-second deadline as a guard, and 475 s is more than half of it, so `internal/bus` now runs in `forced_order_linked_bus_test`, and the other six packages in `forced_order_linked_test`.
In SPLITREADING, `forced_order_linked_bus_test`'s setup took SPLITREADING s, `internal/bus` SPLITREADING s and its whole run SPLITREADING s; `forced_order_linked_test`'s setup took SPLITREADING s, its longest package SPLITREADING s and its whole run SPLITREADING s.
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

## The deadline and the CPUs

Each target's 900-second deadline (`deadline = 900`) stops its whole command: host Go compilation, test listing and package execution included.
R5 counts that deadline as a guard, so a correct run of a target must take at most 450 s.
A target's package deadlines are not extra steps outside that 900-second bound: a setup of more than five minutes leaves Go less than its 10 minutes, so the deadline can end a hung run before Go prints its timeout dump.
Each linked target compiles with all of the leg's four CPUs, and its `go test` runs up to four packages at once (`-p` is GOMAXPROCS, four on four CPUs), each with clusters of hooked servers under the race detector.
Two runs of the script at once in one four-CPU build Job each took 321 to 400 s of setup, and their eight test binaries shared the four CPUs (logs under `infra3149-busreading4-20261219T045110Z/` in the build bucket).
So `forced_order_linked_bus_test` and `forced_order_linked_test` each reserve four CPUs (`cpu:4`), as `//packages/claude-envoy:bun_test` and `//.github/scripts:shellcheck_changed` do.
Bazel 8.9.0 counts a CPU request at 0.6 to admit it (`ResourceManager.java`), so on a leg's four CPUs each starts beside at most one running one-CPU action and starts no other until it ends: the two never run at once.
`forced_order_test`, `forced_order_v2_10_29_test` and `forced_order_daemon_test` reserve one CPU each and can overlap with each other and with the leg's other tests; none of the five is exclusive.
Service initialization, tool and cache setup, the service checks and Bazel analysis are outside those actions and share the leg's `timeout-minutes`, which `targets` writes from the leg's measured time and its tests' deadlines.
