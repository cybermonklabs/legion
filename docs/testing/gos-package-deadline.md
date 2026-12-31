# Go's package deadline

`go test` panics a package that runs longer than ten minutes (`panic: test timed out after 10m0s`), which reads as a failure of the change under test.
The deadline is each package's own, and the time that its test binary waits for slots of [the test connection budget](the-test-connection-budget.md) counts against it.

The tests of `packages/envoy/internal/dispatch/api` are in 21 packages, one for each subject, at `packages/envoy/internal/dispatch/api/tests/<subject>`:
`access`, `asks`, `checks`, `conversations`, `delivery`, `dependencies`, `documents`, `github`, `going`, `graph`, `inbox`, `issuelists`, `issues`, `issuestate`, `legion`, `plain`, `projects`, `rest`, `roundtrips`, `routes` and `search`.
Four of them hold the tests of issues and projects, and a new test goes to the one of its topic:

|Package|What it tests|
|---|---|
|`issues`|an issue's fields, tree, links and steps|
|`issuelists`|the lists of issues and their query plans|
|`issuestate`|status changes, closes, claims and role holders|
|`projects`|projects, priorities and ranks|

A pattern that takes several of them (`./...`, `./internal/dispatch/...`) runs them beside each other on one database service, so each takes longer than it does alone.
Every command that runs one of these packages whole, by name or in a pattern, passes `-timeout 20m`:

```sh
cd packages/envoy
go test $(scripts/nats-server-stamp.sh) -tags testhooks -timeout 20m ./internal/dispatch/api/...
```

Every test file of these packages has the `testhooks` build tag.
Without `-tags testhooks`, `go test` fails such a package that it is given by name (`build constraints exclude all Go files`), and in a pattern it passes over the package and prints nothing about it.
In any other package it leaves out the tests in the files that this tag constrains.

A Legion issue pod does not run any of these packages whole: the shared issue prompt (`packages/daemon/internal/prompts/roles/pod.md`) says what the pod runs and where the rest goes.

CI runs each of these packages under `-race` as a test binary of its own (`.github/workflows/ci.yaml`); the parts that `packages/envoy/internal/dispatch/api/tests/parts.bzl` marks `plain` run a plain build of it.
The target `//packages/envoy/internal/dispatch/api/tests/<subject>:<subject>_test` runs the package's first shard, and where the package has more than one, `<subject>_test_shard_2` onwards run the others.
Each of these shards has a 300-second deadline, set in the package's `BUILD.bazel`, and the targets that run a group of a package's tests have the deadlines that `packages/envoy/internal/dispatch/api/tests/parts.bzl` gives them;
the source-guard tests (`source_guards_test`, in `issuelists`), and two of the tests that grow a database to show that a read at a cut stays bounded (`cut_bounds_test`, in `issuelists`), run by name as targets of their own.
`docs` runs under `-race` as `docs_test` and its numbered shards, each with the deadline set in `packages/envoy/internal/dispatch/docs/BUILD.bazel`.
A command that runs one test of these packages by name (`-run`) needs no deadline of its own.
On a small machine, run one whole Postgres-backed package of the module at a time (`-p 1` with a pattern):
together they share one database service and the machine's CPU, and there the API's tests and those of `docs` each overran the default (`docs/solutions/testing/the-dispatch-servers-go-suites-in-an-issue-pod-run-api-and-docs-alone-with-a-timeout-and-read-the-c-collation-docker-and-bun-failures-as-the-environment-LEGION-752.md`).

To run a named Dispatch API test on the build service, send one Bazel label to the launcher:

```sh
"$LEGION_REMOTE_TEST" --ref "$sha" --owner "$owner" --project "$project" \
  --bazel //packages/envoy/internal/dispatch/api/tests/issues:issues_test \
  --test-arg '-test.run=^(TestEveryRouteThatAnswersStoredTextAnswersItsTreeOnlyUnderTheHeader)$'
```

Set `sha` to the full pushed commit ID, `owner` to the responsible team or login, and `project` to the lowercase Dispatch project key.
Name the package that holds the test's file.
On `<subject>_test`, the name filter selects tests from the whole package, not just the first shard.
The target still applies its configured exclusions and starts its own PostgreSQL.
It can leave out a test that has a file of its name in the package's `no_database_tests/` or `test_membership/<group>/`:
send the label of that group's target instead, which `packages/envoy/internal/dispatch/api/tests/parts.bzl` names.
Bazel's `--test_filter` selects the same test when you run Bazel directly on the target.
A name filter that matches no test of the target fails rather than returning a pass.

Most tests of the capability check in `rest` run in three such groups, because together with the package's other tests they fill `rest_test`'s limit.
A new test in one of the files below needs its empty file in that file's group, or it runs in `rest_test`:
`capability_matrix_posts` for `capability_matrix_{asks,comments,documents,messages}_test.go`, `capability_matrix_issues` for every other `capability_matrix_*_test.go`, and `capability_checks` for every other `capability_*_test.go` and `unreadable_states_test.go`.

`packages/envoy/internal/dispatch/legion`, the Legion state intake, waits rather than computes:
while its tests waited on the real clock, the whole package used 2 % of one core over the 913 s it took alone on a four-CPU CI runner (`/usr/bin/time -v`, job 140689032093).
So a test here waits on an event or on a fake clock, but for the few waits through a span of real time named below, and the tests run beside each other, `storetest.DefaultParallel` of them at once (the package's `TestMain` calls `storetest.SetDefaultParallel`).

The intake reads `packages/envoy/clock`'s clock (`Intake.clock`, `clock.Real()` in production), and the rig (`intakeRig`) hands each intake it starts a `clocktest.Held()` fake (`intakeClock`), whose timers fire only when the test moves it.
A hand-back the intake makes is armed on that fake (`Intake.handBackAfter`, the rig's `park`), and so is a deferred starting point (`startLater`), so each ends at a move of the clock, never by itself.
The fake's moment is the wall clock plus the moves made on it, so a due time is a lower bound:
wall time brings each deadline nearer while the test runs, and once wall time has made a deadline due, the next move of any size fires it, a `rig.runUntil` move of 0 included.
A stalled read moves the intake's clock on by `RequestTimeout` and then ends at once with no answer (`fakeDaemon.stalls`), so it fails at its stall.
A test checks that something did not happen after a barrier on the project's runner (`rig.drained`), or once the rig is quiet (`rig.quiet`: every message delivered, the durable past every message of the rig's the stream acknowledged, nothing in hand, every wake handled, and the same counts before and after a barrier on each runner), not after a span.
The rig records the stream sequence of each publish's acknowledgement (`rig.publishEnvelope`), and quiet wants the durable's ack floor there, or, with a hand-back parked, its delivery there (`rigState.received`):
nats-server acknowledges a publish before it signals the stream's consumers of the message, and a consumer counts the message as pending only at that signal, so between the two the durable's counts say nothing is pending or waiting for an ack.
`rig.judgedOrWaiting` waits for the same thing, the durable's delivery there, before it counts each message the durable has not acknowledged on the project's runner or parked, and `TestAProjectPastTheCapDuringAGoodReadThatGoesQuietIsReadWithinTheMinute` reads INFRA's share of the window only once the durable has delivered there (`rig.storedSeq`).
`TestForcedOrderQuietWaitsForAStoredMessageTheDurableHasNotCounted`, `TestForcedOrderJudgedOrWaitingWaitsForAStoredMessageTheDurableHasNotCounted` and `TestForcedOrderTheWindowOfAProjectPastTheCapWaitsForItsLastMessages` hold that signal (`stream.signal`) and check that quiet, judgedOrWaiting and the window read of `TestAProjectPastTheCapDuringAGoodReadThatGoesQuietIsReadWithinTheMinute` each answer false; `packages/envoy/scripts/forced-order.sh` runs them on the nats-server the module links, as the target `//packages/envoy/scripts:forced_order_dispatch_test`.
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
its own database (`storetest.Open`), its own NATS server (`testnats.URL`), its own fake daemons and its own intake, whose clock, logger (`Intake.log`) and client window (`Intake.stateOptions`, `rig.windowed`) are the rig's.
A test of the client or of a whole read has a fake daemon or a database of its own, and the rest share nothing.
So every top-level test but four calls `t.Parallel()` as its first statement, the read rule's seeds' parent among them, and so does each subtest that builds a rig, a database or a fake daemon of its own, each seed among them.
The four that stay serial say why in a `//nolint:paralleltest // reason` directive immediately above the function:
`TestTheWholeReadLineNamesTheSequenceUnderDispatchsOwnHandler` replaces the process's default logger (`logtest.SetDefault`) on purpose, to read the whole-read line as `cmd/dispatch`'s own handler writes it, through `ReadWhole`, which builds an intake with no logger of its own;
and the three forced-order tests above, which only forced-order.sh builds (`-tags odatrace,testhooks`), install the hooked server's process-wide hook (`testnats.Hook`).
`paralleltest` reports a test with neither `t.Parallel()` nor an explicit exemption.

These tests assert a bound of a few seconds on wall time, and run beside the others too:
`TestFifteenProjectsInSlowReadsLeaveTheWindowAMessageOfAnotherProject` (`usual`, 3 s), `TestEachWriteOfAnotherDaemonEndsTheHoldOfTheMessageBeforeIt` (`readWindow` and a second), `TestASettingDeletedDuringAHoldDropsTheHeldMessage` (5 s) and `TestTheStateReadIsBoundedByTheRequestTimeout` (5 s).
One that misses its bound under that load on a correct product runs alone, with a `//nolint:paralleltest // reason` directive above the function that names the bound.

CI runs it as the target `//packages/envoy/internal/dispatch/legion:legion_test`, with a hard deadline of 3,600 seconds (`deadline = 3600` in `packages/envoy/internal/dispatch/legion/BUILD.bazel`),
and a command that runs the whole package passes `-timeout 20m`:

```sh
cd packages/envoy
go test $(scripts/nats-server-stamp.sh) -tags testhooks -timeout 20m ./internal/dispatch/legion/
```

A Legion issue pod does not run that whole package either: the shared issue prompt says what the pod runs and where the rest goes.

When you add, remove, rename or move a package of `packages/daemon` or `packages/envoy`, run `bazel run //:gazelle` in the same change to update its `BUILD.bazel`.

Daemon packages run in CI as the `go_test` targets Gazelle writes.
On a pull request, `.github/workflows/ci.yaml` selects them by the Bazel package of each changed file (`.github/scripts/ci-required.py`): the required `ci` job and its `package-part` jobs run the small tests.
Full CI runs the medium, large and enormous ones, except the shards of `daemon_test`, which wait for the merge (`.github/scripts/ci-larger-parts.py`); [`CONTRIBUTING.md`](../../CONTRIBUTING.md) says when it runs.
So a new, renamed or moved daemon package needs no CI edit beyond its `BUILD.bazel`.

Envoy's Go tests run the same way: each package's tests are the targets of its `BUILD.bazel`, which CI selects the same way, so a new, renamed or moved Envoy package needs no CI edit beyond its `BUILD.bazel` either.
The `go_test` targets of `internal/dispatch/delivery` and `internal/dispatch/store` set `race = "on"`; a part such as `delivery_alone_test` runs the rows the race build cannot judge in a plain build.
`bazel/test-inventory.sh` checks that every test file has a target and that each declared deadline fits its Bazel timeout and runner.

To run the store's Go tests with the same targets as CI, use the remote runner for all 30 shards and the separate `go_test_part` targets listed below.
`store_test` runs shard 1; `store_test_shard_2` through `store_test_shard_30` each run one of the other shards.
Set `shard_count` to the `shards` value in `packages/envoy/internal/dispatch/store/BUILD.bazel`.
Each target starts its own PostgreSQL server.
`store_builtin_ranker_test` runs a plain build on PostgreSQL 17; `store_down_files_1_test` to `store_down_files_6_test` and `store_generated_sql_test` run the same build on PostgreSQL 18.
The other targets run under the race detector on PostgreSQL 18.
To rerun a test in a separate part, use that part's Bazel label.
For example, use `store_generated_sql_test` for `TestContentRowSecurityMigrationMatchesRegistry` because the shards skip it even when given a test name.
The whole-package `--go packages/envoy ./internal/dispatch/store --race` command instead runs the store tests in one process under Go's package deadline.
For a named test in a direct Go run, use `--go` with `--run`.

Use the deployment's runner at `$LEGION_REMOTE_TEST`.
Set `project` to the lowercase form of your Dispatch project key and `sha` to the full pushed commit ID.
Set `owner` to the login or team responsible for the run.

```sh
(
  set -e
  shard_count=30
  set -- store_test
  shard=2
  while [ "$shard" -le "$shard_count" ]; do
    set -- "$@" "store_test_shard_$shard"
    shard=$((shard + 1))
  done
  for target in "$@" store_down_files_1_test store_down_files_2_test store_down_files_3_test store_down_files_4_test store_down_files_5_test store_down_files_6_test store_drop_index_wait_test store_bm25_ranker_test store_builtin_ranker_test \
    store_table_classes_test store_generated_sql_test store_reads_rest_on_test store_issue_policy_test; do
    "$LEGION_REMOTE_TEST" --project "$project" --owner "$owner" --ref "$sha" --arch arm64 \
      --bazel "//packages/envoy/internal/dispatch/store:$target"
  done
)
```

`packages/daemon/internal/daemon` is the daemon's slow, Postgres-backed package.
CI runs its tests under the race detector, the plugin-pack and step-models parts apart:
`daemon_test` sets `race = "on"` and `shards`, so `daemon_test` and `daemon_test_shard_2` to `daemon_test_shard_<N>` each run the tests whose place in the binary's list falls to that shard, and the test job of their class runs each.
`//packages/daemon:go_vet_e2e` still checks it without the detector.
A test you add, rename or delete lands in a shard with no edit of any list.
[Find the shard for a daemon case in an unfiltered run's test outputs](running-tests-with-bazel.md#case-time-caps).
Each shard has its own PostgreSQL and NATS servers.
`daemon_project_move_test` runs the serial cross-cluster move on its own with that same binary.
On a busy machine it takes longer still (908 s under `-race` on a shared devbox), so a command that runs the whole package, alone or in a pattern that includes it, passes `-timeout 30m`.
Outside Bazel its NATS tests have no `nats_jetstream_pool` service to give them servers (`internal/testnats`), so such a command also names a running nats-server with JetStream, 2.15.3 or later, in both `LEGION_TEST_NATS_URL` and `LEGION_TEST_NATS_MONITOR_URL`;
without them each of those tests fails naming the services and the variables:

```sh
cd packages/daemon
LEGION_TEST_NATS_URL=nats://127.0.0.1:4222 LEGION_TEST_NATS_MONITOR_URL=http://127.0.0.1:8222 \
  go test $(../envoy/scripts/nats-server-stamp.sh) -race -timeout 30m ./internal/daemon/
```

A Legion issue pod does not run that whole package either: the shared issue prompt says what the pod runs and where the rest goes.
