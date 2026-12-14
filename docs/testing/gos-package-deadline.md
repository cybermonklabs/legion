# Go's package deadline

`go test` panics a package that runs longer than ten minutes (`panic: test timed out after 10m0s`), which reads as a failure of the change under test.
`packages/envoy/internal/dispatch/api` alone takes close to that, about 600 s on a workstation, so every command that runs that package, on its own or in a pattern that includes it (`./...`, `./internal/dispatch/...`), passes `-timeout 20m`:

```sh
cd packages/envoy
go test -timeout 20m ./internal/dispatch/api
```

A Legion issue pod does not run that whole package: the shared issue prompt (`packages/daemon/internal/prompts/roles/pod.md`) says what the pod runs and where the rest goes.

CI runs that package under `-race` in `envoy-go-race-api`, the job that runs it by itself, which gives it 70 minutes (`.github/workflows/ci-job-envoy-go-race-api.yaml`, which holds that job's steps);
`envoy-go` leaves it out of its unit legs, and `text-checks` runs its nineteen source-guard tests by name.
`docs` runs under `-race` in `envoy-go-race-docs`, which gives it 60.
A command that runs one of its tests by name (`-run`) needs no deadline of its own.
Run it alone rather than beside the module's other Postgres-backed packages:
together they share one database service and the machine's CPU, and on a small machine `api` and `docs` then each overran the default (`docs/solutions/testing/the-dispatch-servers-go-suites-in-an-issue-pod-run-api-and-docs-alone-with-a-timeout-and-read-the-c-collation-docker-and-bun-failures-as-the-environment-LEGION-752.md`).

`packages/envoy/internal/dispatch/legion`, the Legion state intake, waits rather than computes:
while its tests waited on the real clock, the whole package used 2 % of one core over the 913 s it took alone on a four-CPU CI runner (`/usr/bin/time -v`, job 140689032093).
So a test here waits on an event or on a fake clock, but for the few waits through a span of real time named below, and the tests run beside each other, `storetest.DefaultParallel` of them at once (the package's `TestMain` calls `storetest.SetDefaultParallel`).

The intake reads `internal/clock`'s clock (`Intake.clock`, `clock.Real()` in production), and the rig (`intakeRig`) hands each intake it starts a `clocktest.Held()` fake (`intakeClock`), whose timers fire only when the test moves it.
A hand-back the intake makes is armed on that fake (`Intake.handBackAfter`, the rig's `park`), and so is a deferred starting point (`startLater`) and each bound of the wait for a cut read's late answer (`Intake.awaitLate`), so each ends at a move of the clock, never by itself.
The fake's moment is the wall clock plus the moves made on it, so a due time is a lower bound:
wall time brings each deadline nearer while the test runs, and once wall time has made a deadline due, the next move of any size fires it, a `rig.runUntil` move of 0 included.
A stalled read moves the intake's clock on by `RequestTimeout` and then ends at once with no answer (`fakeDaemon.stalls`), so it fails at its stall.
A test checks that something did not happen after a barrier on the project's runner (`rig.drained`), or once the rig is quiet (`rig.quiet`: every message delivered, the durable past every message of the rig's the stream acknowledged, nothing in hand, every wake handled, and the same counts before and after a barrier on each runner), not after a span.
The rig records the stream sequence of each publish's acknowledgement (`rig.publishEnvelope`), and quiet wants the durable's ack floor there, or, with a hand-back parked, its delivery there (`rigState.received`):
nats-server acknowledges a publish before it signals the stream's consumers of the message, and a consumer counts the message as pending only at that signal, so between the two the durable's counts say nothing is pending or waiting for an ack.
`rig.judgedOrWaiting` waits for the same thing, the durable's delivery there, before it counts each message the durable has not acknowledged on the project's runner or parked.
`TestForcedOrderQuietWaitsForAStoredMessageTheDurableHasNotCounted` and `TestForcedOrderJudgedOrWaitingWaitsForAStoredMessageTheDurableHasNotCounted` hold that signal (`stream.signal`) and check that quiet and judgedOrWaiting each answer false; `packages/envoy/scripts/forced-order.sh` runs them, in envoy-go-race's step on the nats-server the module links.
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

- A whole read's snapshot bounds are timers on the wall clock, not on the intake's clock (`fetchSnapshot`: `context.WithTimeout` for the accept bound, `time.NewTimer` for the transfer bound), so a read of a daemon that answers no snapshot request waits its accept bound out in real time before it reads the address, and a read whose answer begins and never ends waits its transfer bound out.
  The rig's intakes take `rigAcceptBound`, 20 ms, and production's transfer bound, unless the test sets its own (`intakeRig.acceptBound`, `intakeRig.transferBound`).
  A test whose daemon answers some requests and not others sets a longer accept bound, so an answer that comes begins within it on a loaded machine, and each read in it of a daemon that answers none waits that bound in real time:
  3 s at the reads of a daemon that answers no request in `TestAMessageWhoseSnapshotNoDaemonAcceptsIsLoggedWithItsProjectAndReason`, `TestABootOfAProjectWithATypedAddressReadsItOnce`, `TestATakeOverReadsEachProjectWithATypedAddressOnce`, `TestABusAnswerRetiresTheAddressAndKeepsTheCursor` and `TestAnAddressReadThatStartsBehindAFullRunnerIsCutAsItRegisters` (`read_source_test.go`), and in `TestADeferredCrossBaselineSnapshotRetriesInOrderAndRetiresTheAddress` (`fill_test.go`);
  3 s for each bound in `TestTheReadSourceStateTable`, whose rows S2, S5 and S9 wait the accept bound out and S6 the transfer bound;
  300 ms (`short`) in `TestTheSnapshotWireTable`, whose rows of no part 0 and of a late part wait the accept bound out and whose row of no last part waits the transfer bound;
  and `readRuleAcceptBound`, 1 s, at each read of a daemon that answers no request in a read rule seed that turns sources on.
  A test that sets 20 s waits it out only where an answer it expects does not come, which fails the test.

Every other bounded wait here whose end fails the test (`rig.waitFor`, the deadline of a `rig.runUntil` whose false the test fails on, a `testwait.Holds` before a check) ends at its condition, and its bound is the moment the test fails.

A test that runs an intake holds a rig of its own:
its own database (`storetest.Open`), its own NATS account (`testnats.URL`), its own fake daemons and its own intake, whose clock, logger (`Intake.log`) and client window (`Intake.stateOptions`, `rig.windowed`) are the rig's.
A test of the client or of a whole read has a fake daemon or a database of its own, and the rest share nothing.
So every top-level test but seven calls `t.Parallel()` as its first statement, the read rule's seeds' parent among them, and so does each subtest that builds a rig, a database or a fake daemon of its own, each seed among them.
Four of the seven stay serial and say why in a `// Not parallel:` comment on their first line:
`TestTheWholeReadLineNamesTheSequenceUnderDispatchsOwnHandler` replaces the process's default logger (`logtest.SetDefault`) on purpose, to read the whole-read line as `cmd/dispatch`'s own text handler writes it, through `ReadWhole`, which builds an intake with no logger of its own;
`TestABodyLengthItsGzipDoesNotCarryIsNotAllocated` reads the process's allocations (`runtime.ReadMemStats`, `TotalAlloc`), which a test running beside it would add to;
and the two forced-order tests above, which only forced-order.sh builds (`-tags odatrace`), install the hooked server's process-wide hook (`testnats.Hook`).
Nothing checks the marker here:
a test with neither the call nor the comment runs alone for no reason.
The other three of the seven are such tests: `TestAdmissionRankSurvivesBothRecordedPaths`, whose subtests each build a fake daemon and a database of their own and do not call `t.Parallel()` either, `TestAStateEventsStepRoleIsObservedAsAWholeReadObservesIt` and `TestSameLineComparesTheFieldsTheLineReads`.

These tests assert a bound of a few seconds on wall time, and run beside the others too:
`TestReadsInFlightLeaveTheWindowRoomForTheirParts` (`usual`, 3 s), `TestASettingNamingAnotherDaemonFinishesTheOldDaemonsMessagesWithNoRead` (`readWindow` and a second, and `finishedWithin`, 3 s), `TestEachWriteOfAnotherDaemonEndsTheHoldOfTheMessageBeforeIt` (`readWindow` and a second), `TestASettingDeletedDuringAHoldDropsTheHeldMessage` (5 s) and `TestTheStateReadIsBoundedByTheRequestTimeout` (5 s).
One that misses its bound under that load on a correct product runs alone, with a `// Not parallel:` comment that names the bound.

CI's `envoy-go` unit step runs it with `-timeout 20m` (`.github/workflows/ci-job-envoy-go.yaml`),
and a command that runs the whole package passes the same:

```sh
cd packages/envoy
go test -timeout 20m ./internal/dispatch/legion/
```

A Legion issue pod does not run that whole package either: the shared issue prompt says what the pod runs and where the rest goes.

When you add, remove, rename or move a package of `packages/daemon` or `packages/envoy`, run `bazel run //:gazelle` in the same change to update its `BUILD.bazel`.

Daemon packages run in CI as the `go_test` targets Gazelle writes, in the configurations whose patterns hold them in `.github/ci/configurations.json`.
A new daemon package needs no native partition edit:
`daemon-go/legs` holds `//packages/daemon/...`, less its ordered subtractions, and `bazel-shards plan` assigns the full sorted population to contiguous source legs before graph reach or PR placement.
A daemon package you rename or move changes each pattern that names it by its label in the same change.
`.github/ci-notes/ci-job-daemon-go.md` says why the daemon units have their legs.

Envoy's five unit legs are native, not an `envoy-go/legs` Bazel unit.
Their package assignments are the `packages/envoy` entry of `.github/go-legs.yaml`.
When you add, remove, rename or move an Envoy package, update that entry in the same change, keeping each package in one place or documenting its two jobs under `twice`.
A package not yet listed runs in leg 5 with a warning through `unlisted: envoy-go`; that fallback does not replace choosing its assignment.
Keep the Envoy race and API entries used by native placement validation even though those jobs run through Bazel.
The document-service race job also uses native assignments: its three groups are `.github/go-legs/packages/envoy/internal/dispatch/docs.yaml`.
Update the group file's path and manifest assignment if you move or rename the split package.
`.github/ci-notes/ci-job-envoy-go.md`, "How the native package assignments are validated", and `.github/ci-notes/ci-job-envoy-go-race-docs.md`, "How the native test groups are validated", give the native errors and warnings.

For Envoy's modelled jobs, keep each moved package in the appropriate patterns of `.github/ci/configurations.json` as well.
A package under `internal/dispatch/delivery` or `internal/dispatch/store` runs under the race detector alone: `envoy-go-race/packages` holds both trees with `/...`, and the native plain partition leaves them out.
`internal/cipher/natscallout` runs in a native plain leg and in `envoy-go-race/packages` under the detector.
The `lint` job's `.github/scripts/ci-bazel-jobs.test.sh` (its case `every-test-target-in-a-unit`) checks test-target coverage, and `python3 bazel/bazel_patterns.py inventory` prints the configured patterns and executors, not the native assignments.

`packages/daemon/internal/daemon` is the daemon's slow, Postgres-backed package.
CI runs it only under the race detector, once per run, over the three legs of the `daemon-go/race-daemon` unit, whose step is "Test internal/daemon under the race detector" (`.github/workflows/ci-job-daemon-go.yaml`, job `daemon-go-race-legs`).
The plain unit `daemon-go/legs` ("Test the Go daemon") subtracts the package, and `go vet -tags e2e ./...` in the `typecheck` job (`//packages/daemon:go_vet_e2e`) still compiles it without the detector.
The unit's three targets split the package's tests by name:
`daemon_group1_test` and `daemon_group2_test` each run one group of `packages/daemon/internal/daemon/test_groups.bzl` by its `-test.run`, and `daemon_test` skips those two groups, so it runs the last group and every test no group names.
A test you add needs no edit of that file, since `daemon_test` runs it.
A test you rename or delete that a group names needs the same edit in `test_groups.bzl`:
rule 1 of `.github/scripts/go_name_lists.py`, which the `lint` job runs, fails on a name the package does not declare.
`.github/ci-notes/ci-job-daemon-go.md`, "Why internal/daemon's tests run in three legs", says how the groups are balanced.
The figures below were measured while these steps were the `test` job's.
On CI's runners, while the plain step still ran it, it took at most 625 s there over the 49 green main `test` jobs of 2026-11-01 to 2026-11-03, and up to 733.581 s in the jobs whose race step timed out (job 125688799071).
Under `-race` it took up to 570 s over the 51 green `test` jobs of 2026-11-02 and 2026-11-03 that sjawhar/legion#2709 measured, on main and on pull requests, and ran go test's own ten minutes out on main at job 125691048644 of run 41562777668; the race step gives it 30 minutes.
On a busy machine it takes longer still (908 s under `-race` on a shared devbox), so a command that runs the whole package, alone or in a pattern that includes it, passes `-timeout 30m`:

```sh
cd packages/daemon
go test -race -timeout 30m ./internal/daemon/
```

A Legion issue pod does not run that whole package either: the shared issue prompt says what the pod runs and where the rest goes.
