# Notes for the envoy-go-race job's steps

## Native PostgreSQL clients for file restores

`TestADumpTakenBetweenC1AndC2RestoresInParallel` in `internal/dispatch/store` and `TestAPastTimeSearchAnswersTheSameWithTheSpecVectorStoredOnce` in `internal/dispatch/api` dump a database into a file on the runner.
The store test restores with `pg_restore --jobs=4`, which needs a file it can seek.
The service-container wrappers used by streaming restore tests cannot see that file, so both file-restore tests need native clients.
The service runs PostgreSQL 18, and `pg_dump` must be at least the server's major version.
The runner's `pg_wrapper` can still select an older client after `postgresql-client-18` is installed.
`pgclienttest.Require` therefore checks PATH's pair and then `/usr/lib/postgresql/<major>/bin`, and fails rather than skips if neither supplies a suitable pair.

Both workflows call `.github/scripts/install-pg18-client.sh`, which verifies the apt signing key against `PGDG_KEY_SHA256` in the worker Dockerfile before apt reads its index and checks that both installed clients report version 18.
The store test belongs to `store_group1_test`, and the API test belongs to `api_group2_test`.
The `changes` job uses `bazel/bazel-select.sh` to assign the reached targets to legs, so each installer runs only where the leg's target list holds its file-restore test's target.
The five-minute step limit includes the key fetch, apt update and client install.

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
`packages/envoy/scripts/forced-order.sh` applies the server hooks and runs Envoy's forced-order tests with its module-specific tags and race detection.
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
Service initialization, tool and cache setup, the service checks and Bazel analysis are outside those actions and share the unchanged 45-minute job ceiling.

## The store migration checks

Both legs of the `envoy-go-race/store` unit install PostgreSQL 18's client for schema dumps and fetch the real comparison base with `.github/scripts/edited-migrations-base.sh`.
The store test targets run the apply-order, down-file and seed checks under `--config=race`.
The store step sets `DISPATCH_MIGRATION_BASE` and an explicit `DISPATCH_MIGRATION_HEAD` in its environment, and the `envoy-go-race-store` configuration in `.github/ci/configurations.json` passes both through `--test_env`, so both commit values are test inputs.
The tests read those commits from the real checkout.
Both store test targets carry `no-sandbox`, which `test_tags` (`bazel/sh/defs.bzl`) turns into `external`, so Bazel runs them on each invocation and serves no cached result for them.

Store leg 1 runs the cold-migration command before the store tests and connection sampler use its Postgres service.
It builds with `-race`, prints `go version -m` as build-mode evidence, and times `Store.Migrate` on an empty database on `ubuntu-24.04-arm`.
The delivery target remains at most 12 seconds, and the command fails above 20 seconds.
The two-build upgrade suite remains in its existing job under `--config=twobuild`.

The store job's ceiling stays at 45 minutes and its Bazel test timeout stays at 1,800 seconds.
