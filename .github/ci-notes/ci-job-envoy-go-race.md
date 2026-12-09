# Notes for the forced-order test configuration

## The forced-order execution and time budget

The `arm64-forced-order` configuration in `.github/ci/configurations.json` requests four targets from `packages/envoy/scripts/BUILD.bazel` through its `envoy-go-race/forced-order` pattern set.
`forced_order_test` runs the refusal harness.
`forced_order_linked_test` runs `forced-order.sh` on `./internal/testnats/hooktest/`, `./cmd/listener/` and `./internal/dispatch/legion/` against the nats-server version the workspace links.
`forced_order_v2_15_3_test` runs hooktest and listener against v2.15.3.
`forced_order_v2_10_29_test` runs hooktest alone against v2.10.29 and retains its `exclusive` tag because that server writes consumer state in place.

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
The rig opens its database through `storetest.Open`.
The configuration runs in `.github/workflows/ci.yaml#shard`, which starts the shared pinned pgvector-textsearch Postgres service and reads its settings back before running the entry's targets.
That service preloads pg_textsearch 1.5.1, sets `max_connections=1030`, has 1 GiB of shared memory and uses a `pg_isready` health check.
The shard job sets `DISPATCH_TEST_DATABASE_URL` to its service on port 5432.
`bazel-shards run` invokes each group with `--config=ci`, whose `test:ci` settings in `.bazelrc` pass that variable to Bazel's tests; the checkout runner and `forced-order.sh` inherit it.
An absent database cannot make the linked package's run pass: `storetest.Open` fails on GitHub Actions when the URL is absent, and `forced-order.sh` refuses a package whose forced-order tests all skip.

The configuration passes `--test_env=GO_TEST_TIMEOUT=10m` and `--test_timeout=900`.
Each Go package therefore keeps its 10-minute deadline, while Bazel bounds each complete target at 900 seconds, including host Go compilation, test listing and execution.
The linked target's three package deadlines are not three extra 10-minute steps outside that 900-second bound.
The exclusive v2.10.29 target runs alone; the other three targets may overlap.
The shared shard job has a 60-minute ceiling for all targets assigned to its entry, service initialization, tool and cache setup and service checks.
These declarations describe the execution path, not a completed forced-order run.
Execution evidence is each target's result and test log in the shard's Bazel results artifact, read as `docs/testing/which-tests-a-ci-job-ran.md` describes.
