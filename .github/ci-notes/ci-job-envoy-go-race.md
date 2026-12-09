# Notes for the envoy-go-race job's steps

## The forced-order execution and time budget

The `envoy-go-race/forced-order` unit runs four targets from `packages/envoy/scripts/BUILD.bazel`.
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
The rig opens its database through `storetest.Open`, so the forced-order job starts the same pinned Postgres image, settings, shared memory and health check as the other jobs in this workflow.
It sets `DISPATCH_TEST_DATABASE_URL`, passes it to Bazel's tests, reads the service settings back and checks the connection ceiling before the tests run.
An absent database must not turn this proof into skipped tests.

Each Go package keeps its 10-minute `GO_TEST_TIMEOUT`.
Bazel keeps a 900-second timeout for each complete target, including host Go compilation, test listing and package execution inside that target.
The linked target's three package deadlines are not three extra 10-minute steps outside that 900-second bound.
The three non-exclusive targets can overlap, followed by the exclusive v2.10.29 target.
If all three fit concurrently, those are two execution waves of at most 900 seconds each: 30 minutes of test actions.
Service initialization, tool and cache setup, the service checks and Bazel analysis are outside those actions and share the unchanged 45-minute job ceiling.
This arithmetic is not a measured runtime or a guarantee that the scheduler overlaps all three targets.
The expanded linked target has no timing measurement recorded here.

## Runtime proof

On a CI or tester host with the workflow's Go toolchain, Bazel, `patch`, `jq` and Postgres service, set `DISPATCH_TEST_DATABASE_URL` to that service and run from the repository root:

```sh
bazel test --config=ci --test_timeout=900 --test_env=GO_TEST_TIMEOUT=10m --test_env=DISPATCH_TEST_DATABASE_URL --test_output=all //packages/envoy/scripts:forced_order_linked_test
```

The linked target must pass, with a `--- PASS:` line for each of the two Legion tests above and a passing `github.com/sjawhar/envoy/internal/dispatch/legion` package result, not skipped tests or only a successful compile.
For raw test2json evidence, pass `--test_env=RUNNER_TEMP=<evidence-directory>` to the same command and keep the `go-test-events/forced-order-*.jsonl` files that the script writes there.
The normal CI run must also pass the unit's refusal, v2.15.3 and exclusive v2.10.29 targets without changing their package arguments or deadlines.
