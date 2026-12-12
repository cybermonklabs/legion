# Notes for the envoy-go-race job's steps

## The forced-order execution and time budget

The `envoy-go-race/forced-order` unit runs four targets from `packages/envoy/scripts/BUILD.bazel`.
`forced_order_test` runs the refusal harness.
`forced_order_linked_test` runs `forced-order.sh` on `./internal/testnats/hooktest/`, `./internal/bus/`, `./consumernames/`, `./cmd/listener/`, `./internal/dispatch/legion/` and `./internal/topology/` against the nats-server version the workspace links.
`forced_order_v2_15_3_test` runs hooktest, `./internal/bus/`, `./consumernames/` and listener against v2.15.3.
`forced_order_v2_10_29_test` runs hooktest and `./consumernames/` against v2.10.29 and retains its `exclusive` tag because that server writes consumer state in place.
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

The linked and v2.15.3 targets set Go's timeout with `-timeout 12m`.
The other targets keep the 10-minute `GO_TEST_TIMEOUT`.
Every row of `internal/bus` and `consumernames` runs on one copy, an R1 cluster and R3: in run 48123142241 (job 147684657931) `internal/bus` took 409 s on the linked server and 392 s on v2.15.3, and each whole step took under 8 minutes.
A 12-minute package deadline fits the target's 900-second bound if compilation and listing take at most three minutes.
Bazel can end a slower target before Go prints its timeout dump.
Bazel keeps a 900-second timeout for each complete target, including declared Go compilation, test listing and package execution inside that target.
A target's package deadlines are not extra steps outside that 900-second bound.
The three non-exclusive targets can overlap, followed by the exclusive v2.10.29 target.
If all three fit concurrently, those are two execution waves of at most 900 seconds each: 30 minutes of test actions.
Service initialization, tool and cache setup, the service checks and Bazel analysis are outside those actions and share the unchanged 45-minute job ceiling.

## Files read by declared Go

The listener's test targets declare `//:go_work` for the workspace and module files their `go build` and `go list` calls read.
Their existing `//packages/envoy:tree` input supplies the module's sources and fixtures.
`natscallout_test` declares `publishers_go_srcs` over the config and natsgrant libraries for its `go list -deps -export` calls, plus `//:go_work`.
The source group depends on those libraries, not on the test that reads it, so it creates no test dependency cycle.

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
Each target keeps its previous tags, including automatic `external` tags and the v2.10.29 target's `exclusive` tag; none opts into cacheability.
Parts outside this suite do not inherit `daily-compare`.
`runtime-inputs services --bazelrc <absolute-path>` writes job-service identities for `bazel --bazelrc=<absolute-path> test --config=ci`; passing that file is the CI runner's responsibility.
No suite target inherits those keys through `env_inherit`, which would override the file with the client's value.
