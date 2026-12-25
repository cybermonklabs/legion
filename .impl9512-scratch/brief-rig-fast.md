# Brief: the marks rig's world start and teardown (INFRA-9512)

Read `/legion/scratch/tmp/impl9512/brief-common.md` first (rules), then `packages/envoy/AGENTS.md`, `docs/testing.md` and `docs/testing/a-go-test-that-opens-a-nats-client.md` in `/legion/workspaces/cybermonklabs/legion/infra-9512`.

Problem: every natslive test of `internal/fanout/scan` that starts a marks world (`startWorld` / `startMarksWorld` in `scan/*_live_test.go`, over `fanouttest`'s rig: `fanouttest/fanouttest.go`, `cluster.go`, `clients.go`, `nativeaccounts`) spends about 10 to 12 s starting its world and about 6 to 7 s tearing it down on a loaded pod, against a 25 s limit per test or row. Rows whose own steps take 5 to 9 s run 30 to 35 s. Measurements: `/legion/scratch/tmp/impl9512/report-mm-restore-b.md` ("Third turn: item 11 CopyStep rows", logs in `/legion/scratch/tmp/impl9512/mmrestoreD.dclJ/dbg11.log`-`dbg13.log`) and `report-mm-restore-c.md`.

Goal: cut the world's start and teardown as far as the code allows without changing what any test proves.
1. Measure first, in a scratch copy (`cp -a` of `packages/envoy` under `mktemp -d`, `GOWORK=off`): time each phase of one world's start (servers, accounts and the auth callout, each stream and bucket created, the owner's connection, the activation and its first checkpoint) and of its teardown (connection drains, server shutdowns, any fixed wait), with one small marks test such as `TestAMarkDuringThePlainStartReconcileKeepsItsCopy` run three times. Put the table in your report.
2. Cut the largest costs: create independent streams and buckets concurrently, drop fixed sleeps or polls with long intervals in favour of the event they wait for, shorten timeouts that only bound a teardown, reuse what one test may share (only where no test reads it as fresh), and keep every behaviour the tests rely on: stream settings, account grants, identities, cluster size.
3. Prove it changes no test's outcome: run, by name in the scratch copy, at least ten scan marks tests across mm-apply, mm-ends, mm-restore and mm-moveback files plus three rig tests in `fanouttest` (`*_live_test.go` there), before and after, each passing both times, with times. Then apply your change to the shared tree in one batch (re-read each file just before editing; other workers edit scan files but not the rig's files), and run three of those tests there.

Files: the rig in `packages/envoy/internal/fanout/fanouttest/` and `packages/envoy/internal/nativeaccounts/`, and the world helpers in `scan`'s test files only where they start or stop the world (`startWorld` and its teardown); never a test's body. Other workers run tests in the shared tree all along: never leave the shared tree half-changed; edit it only in the final batch.

Pod limits: memory is tight; one go process at a time, every go command with `-p 2`, tests by name, `-parallel 1`, no Bazel.

Checks: `gofmt -l` and `go vet -tags natslive -p 2` on the packages you changed; every patch under `controls/` applies (`git apply --check`), re-cutting any whose context your change moved.

Report path: `/legion/scratch/tmp/impl9512/report-rig-fast.md`, kept current: the phase table before and after, each change, each test's before/after time.
