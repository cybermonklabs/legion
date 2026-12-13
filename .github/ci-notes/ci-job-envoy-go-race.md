# Notes for the envoy-go-race job's steps

## The forced-order execution and time budget

The `envoy-go-race/forced-order` unit runs four targets from `packages/envoy/scripts/BUILD.bazel`.
`forced_order_test` runs the refusal harness.
`forced_order_linked_test` runs `forced-order.sh` on `./internal/testnats/hooktest/`, `./internal/bus/`, `./consumernames/`, `./cmd/listener/`, `./internal/dispatch/legion/` and `./internal/topology/` against the nats-server version the workspace links.
`forced_order_v2_15_3_test` runs hooktest, `./internal/bus/`, `./consumernames/` and listener against v2.15.3.
`forced_order_v2_10_29_test` runs hooktest and `./consumernames/` against v2.10.29.
That server writes a consumer's state file in place, so a read during the write can find the file empty or cut short.
Every reader of the file in these runs reads it again until it is whole (`testnats.AwaitConsumerStored`, `forcedorder.StoredState` and hooktest's `state`), so the target runs beside the others: a busy machine only makes such a reader read again.
The session consumers and the listener refuse 2.10.29, so the v2.10.29 target runs neither `internal/bus` nor listener.

The linked target is the runner for both tests in `internal/dispatch/legion/forced_order_quiet_test.go`:

- `TestForcedOrderQuietWaitsForAStoredMessageTheDurableHasNotCounted`.

- `TestForcedOrderJudgedOrWaitingWaitsForAStoredMessageTheDurableHasNotCounted`.

They hold `stream.signal` after a publish is acknowledged and before the intake's durable counts the message.
They check that neither `quiet` nor `judgedOrWaiting` reports completion while that signal is held, then release it and check the settled cursor and phase.
The file requires `odatrace`; an ordinary `legion_test` run does not execute these tests.
`forced-order.sh` applies the server hooks and runs `go test -tags odatrace -race -run '^TestForcedOrder'`.
It fails a package whose forced-order tests all skip.

The linked target declares the Legion package's `all_files` so its tagged test source is an input even when the default Go configuration excludes it.
`forced_order_linked_go_srcs` also depends on `legion_test`, whose visibility admits the scripts package, to declare the tests' transitive Go sources and embedded files.
The rig opens its database through `storetest.Open`, so the forced-order job starts the same pinned Postgres image, settings, shared memory and health check as the other jobs in this workflow.
It sets `DISPATCH_TEST_DATABASE_URL`, which the `test:ci` configuration in `.bazelrc` supplies to Bazel's tests.
The job reads the service settings back and checks the connection ceiling before the tests run.
An absent database must not turn this proof into skipped tests.

Every target keeps the job's 10-minute `GO_TEST_TIMEOUT`.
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

The four targets run at once, in one wave.
On an empty Go cache, in a four-CPU build Job, the four took 461, 458, 179 and 33 s (linked, v2.15.3, v2.10.29 and the harness).
The three builds that run at once each compile the race standard library and the packages that do not import nats-server, since Go shares its cache between builds but not a compile under way: their builds ended at 334, 334 and 88 s, where one after another they ended at 200, 262 and 277 s.
A lock that made the builds take turns ended the slowest target at 395 s in one Job and at 570 s in another, as the linked build came first or last, so the targets build at once.
Bazel keeps a 900-second timeout for each complete target, including declared Go compilation, test listing and package execution inside that target.
A target's package deadlines are not extra steps outside that 900-second bound: a build of more than five minutes leaves Go less than its 10 minutes, so Bazel can end a hung run before Go prints its timeout dump.
Service initialization, tool and cache setup, the service checks and Bazel analysis are outside those actions and share the unchanged 45-minute job ceiling.

## Files read by declared Go

The listener's test targets declare `//:go_work` for the workspace and module files their `go build` and `go list` calls read.
Their existing `//packages/envoy:tree` input supplies the module's sources and fixtures.
`natscallout_test` declares `publishers_go_srcs` over the config and natsgrant libraries for its `go list -deps -export` calls, plus `//:go_work`.
The source group depends on those libraries, not on the test that reads it, so it creates no test dependency cycle.
`natscallout_test` and the three forced-order server runs also declare `//packages/envoy:tree`.
Native Go examines dependency `_test.go` headers during package loading, even when it does not run those tests.
The tree keeps those headers declared as imports change; its other members are conservative inputs, not additional selected tests.

The forced-order harnesses declare the `all_files` inputs of the packages whose `odatrace` sources they compile.
`go_srcs` alone cannot supply those files when Bazel's Go configuration excludes them.
The refusal harness also declares the hooktest and skiponly fixtures that its Go invocations run.
`distinct_test` declares `//packages/envoy/testcheckout:all_files` because its child `go test .` recompiles that helper as well as its own package.
`bus_test` declares the nested infrastructure module's `tree` as well as the Envoy `go_tree`, because its source census walks both modules and `go_tree` excludes nested modules.
These source-file declarations do not change cache eligibility.

## Tool wrappers and daily registration

The listener's two targets, `natscallout_test`, `distinct_test` and the four forced-order targets declare `tools = ["go"]`.
Their public labels run through `with_tools_test`, which selects the complete declared Go SDK on `PATH` and sets `GOROOT` before executing the inner test.
The Go macros make `<name>_inner` for the four Go targets; the four shell harnesses name their inner targets explicitly.
Every inner target is `manual`, so wildcard test selection runs only its public wrapper.
The shell wrappers retain `checkout.sh` through their inner harness and supply its script-path prefix and the original caller arguments once.
The three server runs share each caller-argument list with their inner harness instead of maintaining two copies.
`forced_order_go_srcs` reads `listener_test_inner`, since the public listener label is now a shell wrapper rather than a Go rule.

All 21 public targets in `envoy-go-race` register `daily-compare` for the scheduled comparison of cached and fresh results.
Each target keeps its previous tags, including automatic `external` tags; none opts into cacheability.
Parts outside this suite do not inherit `daily-compare`.
`runtime-inputs services --bazelrc <absolute-path>` writes job-service identities for `bazel --bazelrc=<absolute-path> test --config=ci`; passing that file is the CI runner's responsibility.
No suite target inherits those keys through `env_inherit`, which would override the file with the client's value.
