# Notes for the envoy-go-race job's steps

## The forced-order execution and time budget

The `envoy-go-race/forced-order` unit runs four targets from `packages/envoy/scripts/BUILD.bazel`.
`forced_order_test` runs the refusal harness.
`forced_order_linked_test` runs `forced-order.sh` on `./internal/testnats/hooktest/`, `./internal/bus/`, `./consumernames/`, `./cmd/listener/` and `./internal/dispatch/legion/` against the nats-server version the workspace links.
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
Bazel keeps a 900-second timeout for each complete target, including host Go compilation, test listing and package execution inside that target.
A target's package deadlines are not extra steps outside that 900-second bound.
The three non-exclusive targets can overlap, followed by the exclusive v2.10.29 target.
If all three fit concurrently, those are two execution waves of at most 900 seconds each: 30 minutes of test actions.
Service initialization, tool and cache setup, the build of `pg-counters`, the service checks, the service's two readings (a minute each at most) and Bazel analysis are outside those actions and share the 45-minute job ceiling.

## The wrapper around the forced-order test binaries

`internal/dispatch/legion` and `cmd/listener` are on `.github/scripts/database-users.sh`'s list, so their forced-order binaries are measured as every other run of a listed package is (.github/ci-notes/ci-database-cost.md#the-cpu-time-of-each-envoy-go-test-binary).
The forced-order step names `.github/scripts/go-cpu-exec.py` in its `go-cpu-exec` input, and Bazel runs each target of the unit under it.
The wrapper runs a harness as it is, with the environment Bazel gives it and no row (its header).
So `forced-order.sh` receives `GO_CPU_DIR` (`$RUNNER_TEMP/go-test-events/cpu`), `DATABASE_COST_DIR` (`$RUNNER_TEMP/go-test-events/database-cost`) and the wrapper's other variables from the bazel-test action.
The step also passes `--test_env=RUNNER_TEMP`, so `forced-order.sh` keeps its `go test -json` stream in `$RUNNER_TEMP/go-test-events/forced-order-*.jsonl`, at the top of the job's artifact.
Where the two directories are `cpu/` and `database-cost/` beside those events, `forced-order.sh` passes `-exec <repository>/.github/scripts/go-cpu-exec.py` to its `go test -list` and to its test run.
Each test binary then gets a native row in `cpu/`, the checkpoint counters of the job's Postgres around it, and its testdbcost spans in `database-cost/`.
`.github/scripts/database_cost.py` pairs each row with its package's execution in the events file, as it pairs a native leg's row.
As the other jobs of this workflow do, the job builds `pg-counters` before its tests, reads its service before and after them, and uploads `go-test-events/`.

daemon-go's `legs` step runs `forced_order_daemon_test` and `forced_order_daemon_v2_15_3_test` under its own `go-cpu-exec` input, so those runs receive the same two variables.
That step passes no `RUNNER_TEMP`, so there `forced-order.sh` runs no wrapper and keeps its events in its temporary directory.
Each case of `forced_order_test` sets a `RUNNER_TEMP` of its own or none, so no case runs the wrapper or writes into this job's artifact.
With `-exec`, go caches no test result, so the list run executes each binary on every call; its row holds `-test.list`, so the database cost reader pairs it with no execution.
The wrapper's two readings of each binary run inside its target's 900-second bound, and the wrapper stops each reading at 10 s.
