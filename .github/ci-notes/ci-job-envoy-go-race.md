# Notes for the forced-order targets

## The forced-order execution and time budget

Four targets of `packages/envoy/scripts/BUILD.bazel` run the forced-order proofs, which a test leg of `.github/workflows/ci.yaml` runs wherever a change reaches them (.github/ci-notes/ci.md#how-targets-selects-each-legs-tests-from-the-graph).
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
The rig opens its database through `storetest.Open`, so it uses the test leg's Postgres service, with the pinned image, settings, shared memory and health check every leg's service has.
It reads `DISPATCH_TEST_DATABASE_URL`, which the `test:ci` configuration in `.bazelrc` supplies to Bazel's tests.
The leg reads the service settings back and checks the connection ceiling before the tests run.
An absent database must not turn this proof into skipped tests.

The linked and v2.15.3 targets set Go's timeout with `-timeout 12m`.
The other targets keep the 10-minute `GO_TEST_TIMEOUT`.
Every row of `internal/bus` and `consumernames` runs on one copy, an R1 cluster and R3: in run 48123142241 (job 147684657931) `internal/bus` took 409 s on the linked server and 392 s on v2.15.3, and each whole step took under 8 minutes.
A 12-minute package deadline fits the target's 900-second bound if compilation and listing take at most three minutes.
Bazel can end a slower target before Go prints its timeout dump.
Bazel keeps a 900-second timeout for each complete target, including host Go compilation, test listing and package execution inside that target.
A target's package deadlines are not extra steps outside that 900-second bound.
The three non-exclusive targets can overlap with each other and with the leg's other tests, and the exclusive v2.10.29 target runs alone.
Service initialization, tool and cache setup, the service checks and Bazel analysis are outside those actions and share the leg's `timeout-minutes`, which `targets` writes from the leg's measured time and its tests' deadlines.
