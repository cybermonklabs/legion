# Go's package deadline

`go test` panics a package that runs longer than ten minutes (`panic: test timed out after 10m0s`), which reads as a failure of the change under test.
`packages/envoy/internal/dispatch/api` alone takes close to that, about 600 s on a workstation, so every command that runs that package, on its own or in a pattern that includes it (`./...`, `./internal/dispatch/...`), passes `-timeout 20m`:

```sh
cd packages/envoy
go test -tags testhooks -timeout 20m ./internal/dispatch/api
```

`-tags testhooks` builds the test hooks and the tests that use one (`packages/envoy/cmd/dispatch/README.md`, "Tests"); without it the package checks the production build, where such a test is left out, skips, or runs against a production twin that does nothing.

A Legion issue pod does not run that whole package: the shared issue prompt (`packages/daemon/internal/prompts/roles/pod.md`) says what the pod runs and where the rest goes.

CI runs that package under `-race` as one race binary in eight shards in the `test-arm64` legs, `api_test` and `api_test_shard_2` to `api_test_shard_8`, each with a hard deadline of 900 seconds (`deadline = 900` in `packages/envoy/internal/dispatch/api/BUILD.bazel`);
its source-guard tests run by name as targets of their own in the same legs.
`docs` runs under `-race` in the same legs as `docs_test` and its numbered shards, each with the deadline set in `packages/envoy/internal/dispatch/docs/BUILD.bazel`.
A command that runs one of its tests by name (`-run`) needs no deadline of its own.
Run it alone rather than beside the module's other Postgres-backed packages:
together they share one database service and the machine's CPU, and on a small machine `api` and `docs` then each overran the default (`docs/solutions/testing/the-dispatch-servers-go-suites-in-an-issue-pod-run-api-and-docs-alone-with-a-timeout-and-read-the-c-collation-docker-and-bun-failures-as-the-environment-LEGION-752.md`).

`packages/envoy/internal/dispatch/legion`, the Legion state intake, waits rather than computes:
while its tests waited on the real clock, the whole package used 2 % of one core over the 913 s it took alone on a four-CPU CI runner (`/usr/bin/time -v`, job 140689032093).
So a test here waits on an event or on a fake clock, but for the few waits through a span of real time named below, and the tests run beside each other, `storetest.DefaultParallel` of them at once (the package's `TestMain` calls `storetest.SetDefaultParallel`).

The intake reads `internal/clock`'s clock (`Intake.clock`, `clock.Real()` in production), and the rig (`intakeRig`) hands each intake it starts a `clocktest.Held()` fake (`intakeClock`), whose timers fire only when the test moves it.
A hand-back the intake makes is armed on that fake (`Intake.handBackAfter`, the rig's `park`), and so is a deferred starting point (`startLater`), so each ends at a move of the clock, never by itself.
The fake's moment is the wall clock plus the moves made on it, so a due time is a lower bound:
wall time brings each deadline nearer while the test runs, and once wall time has made a deadline due, the next move of any size fires it, a `rig.runUntil` move of 0 included.
A stalled read moves the intake's clock on by `RequestTimeout` and then ends at once with no answer (`fakeDaemon.stalls`), so it fails at its stall.
A test checks that something did not happen after a barrier on the project's runner (`rig.drained`), or once the rig is quiet (`rig.quiet`: every message delivered, the durable past every message of the rig's the stream acknowledged, nothing in hand, every wake handled, and the same counts before and after a barrier on each runner), not after a span.
The rig records the stream sequence of each publish's acknowledgement (`rig.publishEnvelope`), and quiet wants the durable's ack floor there, or, with a hand-back parked, its delivery there (`rigState.received`):
nats-server acknowledges a publish before it signals the stream's consumers of the message, and a consumer counts the message as pending only at that signal, so between the two the durable's counts say nothing is pending or waiting for an ack.
`rig.judgedOrWaiting` waits for the same thing, the durable's delivery there, before it counts each message the durable has not acknowledged on the project's runner or parked, and `TestAProjectPastTheCapDuringAGoodReadThatGoesQuietIsReadWithinTheMinute` reads INFRA's share of the window only once the durable has delivered there (`rig.storedSeq`).
`TestForcedOrderQuietWaitsForAStoredMessageTheDurableHasNotCounted`, `TestForcedOrderJudgedOrWaitingWaitsForAStoredMessageTheDurableHasNotCounted` and `TestForcedOrderTheWindowOfAProjectPastTheCapWaitsForItsLastMessages` hold that signal (`stream.signal`) and check that quiet, judgedOrWaiting and the window read of `TestAProjectPastTheCapDuringAGoodReadThatGoesQuietIsReadWithinTheMinute` each answer false; `packages/envoy/scripts/forced-order.sh` runs them on the nats-server the module links, as the target `//packages/envoy/scripts:forced_order_linked_test`.
`rig.runUntil` waits for a condition, and each time the rig is quiet and the condition does not hold, it moves the clock forward to the earliest deadline armed on it, within the budget of moves the test gives it.
The move only goes forward (`clocktest.Fake.Advance`):
the hand-back it fires is redelivered while the move still runs, and a reading the intake makes meanwhile moves the clock on by the test's jump, which a move that ends at its own target (`clocktest.Fake.SetWhen`, as `Set`) would take back.
That budget bounds the moves `runUntil` makes, not what wall time made due:
a hand-back armed past the budget by less than the wall time since it was armed still comes back within it.
So a test whose assertion is the length of a hand-back checks the delay the hand-back's line names (`heldLine`).
`rig.waitFor` and `rig.runUntil` ask their condition through `testwait.HoldsOnChange` with the rig's source of changes (`rigChanges`), whose channel `HoldsOnChange` takes before each question, so a change that lands while the condition reads the rig wakes the next question at once.
The rig signals each change of its own state that a condition reads: a line its intakes log, a call deferred on its clock or made, a hand-back parked, handed back, released or dropped at a stop, a wake sent or handled, and the stream sequence of a publish.
The rig has no signal for the durable's counts in NATS, the rows in Postgres, the intake's own state or the fake daemons' reads, so a wait still polls for those: every 25 ms in `rig.waitFor` and every `testwait.Poll` in `rig.runUntil`.

These waits pass a span of real time, and stay:

- `TestAFailedWholeReadSetsNoRun` is the one test that keeps production's hand-back (`rig.startHandingBackOnNATS`), so it waits for NATS's own redelivery a `holdAtLeast`, one second, after `NakWithDelay`, and that redelivery stays proven end to end in this package.

- The read rule's seeds (`read_rule_model_test.go`) keep the fallback waits they had at the merge base:
  `settle` waits up to 10 s for every message to reach the intake, and `burstStep` up to 3 s for the burst's read to be decided, up to 5 s for the messages that fill the runner to wait behind it, and up to 5 s for the messages past the cap to reach the intake.
  Each ends at its condition, and passes its whole span where its condition does not come.
  The take-over of a burst whose message past a gap holds the read waits up to 3 s for that message to be judged:
  parked, its read at the daemon, or acknowledged with the intake idle (no whole read in flight, no call that `callRead` queued and no message waiting on INFRA's runner), which ends the wait where the message holds no read and calls for none.
  A message of a store the cursor drops is acknowledged before the read it calls for (`callRead`), queued on INFRA's runner behind it, reaches the daemon, so that wait ends at the read, or once the call has ended with no read.
  A take-over that finds the burst's read held at its daemon waits for the client's window (`readRuleWindow`, 3 s) to end that read;
  no seed of `readRuleRows` does.
  Three `rig.runUntil` waits of the seeds go on where they answer false, whether their deadline passed or the rig was quiet with nothing armed within their moves:
  `stopsAnsweringStep` waits up to (reads+2) times 1.5 s for the daemon to be read that many times, and goes on to the checks either way;
  `finish` waits up to `readRuleSettle` (2 s) for the durable's ack floor to reach the last message, and where it does not, takes the durable over and waits up to `readRuleFloor` (135 s), whose end fails the seed;
  and `awaitCaughtUp` waits up to `readRuleCatchUp` (75 s) for the cursor to catch up, and where the rig is then quiet with nothing armed and the cursor owes a failed read that no message holds, has the daemon publish its next message and waits again, up to three times, and fails the seed otherwise.

- `TestABurstOfMessagesThatCallForReadsMakesOneReadAMinute`'s daemon answers each read 200 ms late in real time (`fakeDaemon.slows`).

Every other bounded wait here whose end fails the test (`rig.waitFor`, the deadline of a `rig.runUntil` whose false the test fails on, a `testwait.Holds` before a check) ends at its condition, and its bound is the moment the test fails.

A test that runs an intake holds a rig of its own:
its own database (`storetest.Open`), its own NATS account (`testnats.URL`), its own fake daemons and its own intake, whose clock, logger (`Intake.log`) and client window (`Intake.stateOptions`, `rig.windowed`) are the rig's.
A test of the client or of a whole read has a fake daemon or a database of its own, and the rest share nothing.
So every top-level test but four calls `t.Parallel()` as its first statement, the read rule's seeds' parent among them, and so does each subtest that builds a rig, a database or a fake daemon of its own, each seed among them.
The four that stay serial say why in a `//nolint:paralleltest // reason` directive immediately above the function:
`TestTheWholeReadLineNamesTheSequenceUnderDispatchsOwnHandler` replaces the process's default logger (`logtest.SetDefault`) on purpose, to read the whole-read line as `cmd/dispatch`'s own text handler writes it, through `ReadWhole`, which builds an intake with no logger of its own;
and the three forced-order tests above, which only forced-order.sh builds (`-tags odatrace`), install the hooked server's process-wide hook (`testnats.Hook`).
`paralleltest` reports a test with neither `t.Parallel()` nor an explicit exemption.

These tests assert a bound of a few seconds on wall time, and run beside the others too:
`TestFifteenProjectsInSlowReadsLeaveTheWindowAMessageOfAnotherProject` (`usual`, 3 s), `TestASettingNamingAnotherDaemonFinishesTheOldDaemonsMessagesWithNoRead` (`readWindow` and a second, and `finishedWithin`, 3 s), `TestEachWriteOfAnotherDaemonEndsTheHoldOfTheMessageBeforeIt` (`readWindow` and a second), `TestASettingDeletedDuringAHoldDropsTheHeldMessage` (5 s) and `TestTheStateReadIsBoundedByTheRequestTimeout` (5 s).
One that misses its bound under that load on a correct product runs alone, with a `//nolint:paralleltest // reason` directive above the function that names the bound.

CI runs it as the target `legion_test`, with a hard deadline of 3,600 seconds (`deadline = 3600` in `packages/envoy/internal/dispatch/legion/BUILD.bazel`),
and a command that runs the whole package passes `-timeout 20m`:

```sh
cd packages/envoy
go test -tags testhooks -timeout 20m ./internal/dispatch/legion/
```

A Legion issue pod does not run that whole package either: the shared issue prompt says what the pod runs and where the rest goes.

When you add, remove, rename or move a package of `packages/daemon` or `packages/envoy`, run `bazel run //:gazelle` in the same change to update its `BUILD.bazel`.

Daemon packages run in CI as the `go_test` targets Gazelle writes.
The `targets` job of `.github/workflows/ci.yaml` selects them from the graph, each in the test job of its class, so a new, renamed or moved daemon package needs no CI edit beyond its `BUILD.bazel`.

Envoy's Go tests run the same way: each package's tests are the targets of its `BUILD.bazel`, which the `targets` job selects from the graph, so a new, renamed or moved Envoy package needs no CI edit beyond its `BUILD.bazel` either.
The `go_test` targets of `internal/dispatch/delivery` and `internal/dispatch/store` set `race = "on"`; a part such as `delivery_alone_test` runs the rows the race build cannot judge in a plain build.
`bazel/test-inventory.sh`, which the graph checks run (`.github/scripts/graph-checks.sh`), checks that every test file is in a test target.
`.github/ci-notes/ci-job-targets.md#the-job-layout` describes the test jobs and their legs.

To check the whole store package as CI does, run all six store race targets with the remote runner.
`store_test` runs shard 1; `store_test_shard_2` through `store_test_shard_6` each run one of the other shards.
Each target runs under the race detector and starts its own PostgreSQL server.
The whole-package `--go packages/envoy ./internal/dispatch/store --race` command instead runs the store tests in one process under Go's package deadline.
Keep `--go` with `--run` for a named test.

Use `legion/remote-test/legion-remote-test.sh` from the deployment repository.
Set `project` to the lowercase form of your Dispatch project key, such as `infra`, and `sha` to the full commit ID on the remote repository.
Set `owner` to the Theorem login or team responsible for the run.

```sh
(
  set -e
  for target in store_test store_test_shard_2 store_test_shard_3 \
      store_test_shard_4 store_test_shard_5 store_test_shard_6; do
    legion-remote-test.sh --project "$project" --owner "$owner" --ref "$sha" --arch arm64 \
      --bazel "//packages/envoy/internal/dispatch/store:$target"
  done
)
```

`packages/daemon/internal/daemon` is the daemon's slow, Postgres-backed package.
CI runs its tests under the race detector, the plugin-pack and step-models parts apart: `daemon_test` and `daemon_group1_test` to `daemon_group5_test` set `race = "on"`, and the test job of their class runs each.
`//packages/daemon:go_vet_e2e` still compiles it without the detector.
Those six targets split the package's tests by name:
each `daemon_group<N>_test` runs one group of `packages/daemon/internal/daemon/test_groups.bzl` by its `-test.run`, and `daemon_test` skips those five groups, so it runs the last group and every test no group names.
A test you add needs no edit of that file, since `daemon_test` runs it.
A test you rename or delete that a group names needs the same edit in `test_groups.bzl`:
rule 1 of `.github/scripts/go_name_lists.py`, which `.github/scripts/graph-checks.sh` runs in leg 1 of `test-arm64` (or in `targets` on the routes with no arm64 leg), fails on a name the package does not declare.
A test you move to another group leaves the one it was in: rule 5 fails a name two groups list, or one a group runs that `daemon_test`'s skip does not take, since CI would run it twice.
`.github/ci-notes/ci-job-daemon-go.md`, "Why internal/daemon's tests run in three legs", says how the groups are balanced, the six targets they now are among them.
The figures below were measured while these steps were the `test` job's.
On CI's runners, while the plain step still ran it, it took at most 625 s there over the 49 green main `test` jobs of 2026-11-01 to 2026-11-03, and up to 733.581 s in the jobs whose race step timed out (job 125688799071).
Under `-race` it took up to 570 s over the 51 green `test` jobs of 2026-11-02 and 2026-11-03 that sjawhar/legion#2709 measured, on main and on pull requests, and ran go test's own ten minutes out on main at job 125691048644 of run 41562777668; the race step gives it 30 minutes.
On a busy machine it takes longer still (908 s under `-race` on a shared devbox), so a command that runs the whole package, alone or in a pattern that includes it, passes `-timeout 30m`.
Outside Bazel its NATS tests have no `nats_jetstream_pool` service to give them servers (`internal/testnats`), so such a command also names a running nats-server with JetStream, 2.15.3 or later, in both `LEGION_TEST_NATS_URL` and `LEGION_TEST_NATS_MONITOR_URL`; without them each of those tests fails naming the services and the variables:

```sh
cd packages/daemon
LEGION_TEST_NATS_URL=nats://127.0.0.1:4222 LEGION_TEST_NATS_MONITOR_URL=http://127.0.0.1:8222 \
  go test -race -timeout 30m ./internal/daemon/
```

A Legion issue pod does not run that whole package either: the shared issue prompt says what the pod runs and where the rest goes.
