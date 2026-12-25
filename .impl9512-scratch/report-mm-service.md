# Report: block mm-service (INFRA-9512), worker MmService

Status: in progress (started 2026-12-25 ~05:20Z).
Workspace: `/legion/workspaces/cybermonklabs/legion/infra-9512`. No commit, no jj/git write, no Bazel.

## Decisions
- 05:3xZ Main approved `MarksLoopConfig.Bind func(partition uint32, p *Partition) (HoldPositions, PendingSeam)` in
  scan/marks_loop.go: newMarksLoop calls it once before the acquisition's first step, and the loop uses what it
  returns in place of Holds and Pending. The service's Bind records each partition by number (RetireEnd,
  BatchBoundReached routing, MarkStats) and returns (p, p). Main asked for a test row showing a BatchBoundReached
  during an activation's rebuild reaches the service's hook, seen failing first.
- The service in the shared tree equals stage-b 77ea9a21's service (diff of ws-aux's merge and the shared tree:
  only moveback.go/moveback_test.go, ours, and resolver_live_test.go's branch rows differ). It has no fan-out
  series beyond the guard's unreadable counter, no served-series test, no lag gauge, no standing-mark series and no
  move-back subscription (part (11)).
- 05:4xZ Main approved `service.Options.Marks *MarksOptions` with a condition. When it is nil, Run wires no mark
  step, hook or mark series, so INFRA-8633's own service tests (which register their own fake hooks after Run:
  TestAHookRegisteredTwiceFailsTheServicesStart, TestAPendingSessionStops…) stay unchanged. When it is set, Run
  registers all four hooks before its goroutine starts, whatever ENVOY_FANOUT_MARKS reads. The reason: the block
  wants the service to register the hooks itself (tests customise through MarksTestHooks.WrapRetireEnd), and
  doing that always would break INFRA-8633's tests and file. Condition: the production path always sets
  Options.Marks, and TestTheMarkHooksAreRegisteredBeforeTheFirstActivation builds the service through the
  program's own options construction. That construction is now `service.ProgramOptions(values, pinned, logger)`,
  which cmd/fanout's main calls in place of its former unexported `options`, so the test fails if it leaves Marks
  nil.
- Settings: ENVOY_FANOUT_MARKS takes on or off; ENVOY_MARKS_ON_OBJECT is none or gs://<bucket>/<name>, refused
  otherwise, while empty or unset is a failed read and accepted (marksobject.New("")); ENVOY_FANOUT_OWNER_LANES is
  empty (accepted) or comma-separated tokens of `^[a-z0-9-]{1,64}$` (native.MarkOwnerMaxBytes), no trimming, an
  empty entry refused. Values gains Marks, MarksOnObject and OwnerLanes, placed at the struct's end so gofmt does
  not realign INFRA-8633's fields. The plan's `service.Options.OwnerLanes` is `Options.Settings.OwnerLanes` (the
  settings live in Values).
- INFRA-8633's TestStartupRefusesEachMalformedSettingByName had an `ENVOY_FANOUT_MARKS=on` refused row. Decision 3
  now accepts on, so I moved that row to the boot rows (`ENVOY_FANOUT_MARKS=on boots`) and updated its doc comment.
  INFRA-8633's control `marks-on-accepted.patch` (it makes the table take on) no longer applies and has no meaning
  on this branch; see Controls.

## Files
- `internal/fanout/scan/marks_loop.go` (approved, my lines only): `MarksLoopConfig.Bind` and three lines in
  newMarksLoop.
- `internal/fanout/service/settings.go`: the three rows, Values fields, parse, `readOwnerLanes`.
- `internal/fanout/service/service.go`: `Options.LagReadHooks`, `Options.Marks`, `ProgramOptions`, check of the
  marks times, armConfig takes the mark wiring (and passes LagReadHooks as scan.Config.MarksHooks), Run wires
  marks (`newMarks`, `registerMarks`, `registerMarkSeries`, the object read loop).
- `internal/fanout/service/marks.go` (new): MarksOptions, RetireEndFunc, MarksTestHooks, the partition register
  filled by Bind, routed RetireEnd and BatchBoundReached, `StandingMarks`, object read loop.
- `internal/fanout/service/marks_series.go` (new): the nine series as one gauge group.
- `cmd/fanout/main.go`: calls `service.ProgramOptions`; the local `options` is gone.
- `cmd/fanout/settings_live_test.go`: malformed and accepted cases of the three rows.
- `cmd/fanout/main_live_test.go`: `ENVOY_FANOUT_MARKS=on` moved from the refused rows to the boot rows.
- Service tests (new, natslive, each top-level test starts with t.Parallel()): `marks_rig_live_test.go` (helpers:
  marksWorld over the hold world, with the planted plain-start keys, owner marks, lane answers, records, copies,
  awaitRegistered and awaitGate), `marks_hooks_live_test.go`, `marks_series_live_test.go` (with the served-series
  test), `marks_standing_live_test.go`, `marks_waiting_live_test.go`.
- `internal/fanout/controls/mm-vmail-apply-while-off.patch`: re-cut (header kept) for the Bind lines' context.
- `internal/fanout/controls/marks-on-accepted.patch`: deleted (INFRA-8633's; the row it guarded refused `on`,
  which Decision 3 now accepts). Replaced by `marks-accepts-maybe.patch`: the table reads any word other than on
  as off. It must fail the `ENVOY_FANOUT_MARKS=maybe` rows of both settings tests. Main agreed.

## Tests
| Test | Red seen | Pass |
| --- | --- | --- |
| TestEverySettingRefusesAMalformedValueByName (cmd/fanout) | `settings_live_test.go:109: malformed names ENVOY_MARKS_ON_OBJECT, which is no row of the table` (and OWNER_LANES; accepted rows likewise); `ENVOY_FANOUT_MARKS=on_is_accepted: ... invalid ENVOY_FANOUT_MARKS "on": want off, since this release carries no mark work` | PASS 0.70s (every subtest at most 0.04s) |
| TestTheMarkHooksAreRegisteredBeforeTheFirstActivation (service): row "the program's options register every hook" (8 replicas of `service.ProgramOptions`, marks on and off: each test registration answers ErrHookRegistered "a second time" and stops the service; a ninth replica runs partition 0 without stopping) and row "a batch bound reaches the session's partition" (Batch 4, record write held, 6 later sources: the bound passes the checkpoint over P; after the release the record stands at N 1, the first id gets no answer within 3 s, and the owner's retry is answered applied) | through controls: mm-service-hook-after-activation and mm-service-program-no-marks → `marks_hooks_live_test.go:64: with ENVOY_FANOUT_MARKS on false the test's RegisterStandingMark answered <nil>, want ErrHookRegistered for a second registration`; mm-service-bound-unrouted → `marks_hooks_live_test.go:110: the mark the batch bound settled: fan-out answered the mark f99e… of ses_hook_bound_0 with {… Applied:0x… …}, want no answer` | PASS 35.63s (rows 17.94s, 17.69s) under load; earlier 22.05s |
| TestTheServiceServesEveryMarkSeries (rows: under none from the start, 11 partitions; a named object absent then present) | not run | not run |
| TestTheServiceServesEverySeriesOfItsList (served-series list) | written with -update first (the file did not exist), then the run against it; no separate red | PASS 15.76s; `testdata/served-series.txt` holds the nine mark gauges and envoy_unreadable_subject_total; MmAlerts told |
| TestTheStandingMarkHookListsEveryStandingMark (rows: standing records of 2 partitions plus an applied mark; write-backs after a restart, with the object stand-in present) | not run | not run |
| TestTheMoveBackSubscriptionChecksTheSender | skips unconditionally: "waits on INFRA-8633's part (11): the envoy.fanout.v1.moveback subscription" (Main's ruling); compiles (vet clean) | stand-in proof not done |
| TestTheLagSeriesShareThePartitionLabel | skips unconditionally: "waits on INFRA-8633's lag gauge envoy_fanout_partition_lag_seconds"; compiles | proof not done |

Checks run: `go -C packages/envoy vet -tags natslive -p 2 ./internal/fanout/service/ ./cmd/fanout/ ./internal/fanout/scan/`
clean (scan vetted before MmFrontier's marks_frontier_storage_live_test.go broke the scan test build; service vetted
again after the last test edits: no output). `gofmt -l` on my files: empty. `git apply --check` on
marks-accepts-maybe, mm-vmail-apply-while-off, partition-count-accepts-257: ok. The full controls/ sweep is not yet
run.

## Controls
| Control | Test | Status |
| --- | --- | --- |
| marks-accepts-maybe (replaces marks-on-accepted) | `ENVOY_FANOUT_MARKS=maybe` rows of TestEverySettingRefusesAMalformedValueByName and TestStartupRefusesEachMalformedSettingByName | proven on the settings test (scratch, reversed): `settings_live_test.go:99: the start with ENVOY_FANOUT_MARKS maybe exited 1, logging "…fan-out HTTP listen failed…"; want 2 and a line naming ENVOY_FANOUT_MARKS`. The startup row (builds the binary) not run |
| mm-vmail-apply-while-off (re-cut) | TestRefusedOffComesAheadOfEveryHold (scan) | proof running |
| mm-service-hook-after-activation (the block's "a hook registered after the first activation") | the test above, first row | proven, line above |
| mm-service-program-no-marks (Main's condition: ProgramOptions sets no Marks) | the test above, first row | proven, line above |
| mm-service-bound-unrouted (the bound hook reaches no partition) | the test above, second row | proven, line above |
| mm-service-bound-route-owned-only (route the bound only to arm-listed partitions) | the rebuild row | WITHDRAWN: it did not fail its row (PASS 18.33s). Instrumented, the bound fired with the partition already listed; routing SetPending only through listed partitions also left a rebuilt mark's checkpoint below P (8 < 9 over 8 s). No step of the activation reached part (2) before the arm lists the partition, so the row became the running-replica bound row and the control was deleted. Main told. |
| a gate that holds the marked session's copies (block's) | TestAMarkDuringTheGateHoldsNoCopy | test not written |
| mm-vlongstop-label-form | TestTheServiceServesEveryMarkSeries | not written |
| mm-vlongstop-skip-held-at-start, -skip-held-later, -no-markpending-hold, mm-vcopy-checkpoint-past-mark, mm-vcopy-cr36-hold-past-bound | the scan rows below | not written |

## Departures
- Standing marks: spec v19's crossings row says "`RegisterStandingMark(func() ([]StandingMark, error))`, ...,
  answered from the core's published snapshot", and the block says "answered read-only from a snapshot of the
  replica's partitions' standing marks that each partition's loop publishes through an atomic pointer at each
  change, with no lock held across a store read, at most M entries". So the reader is now built that way: the
  marks loop's setView (the one writer of its views) publishes the standing list through
  `marksLoop.standing atomic.Pointer[[]StandingMark]` whenever a view's standing record changes
  (scan/marks_loop.go: one field and setView; scan/marks_stats.go: `publishStanding`, `Partition.StandingMarks`).
  The service reads each owned partition's snapshot with no loop lock and no store read, and cuts the list at
  topology.MarkStandingMax. MarkStats is unchanged.
- `envoy_fanout_standing_marks`, its oldest age, and the "an error exports no standing-mark series" clause belong
  to INFRA-8633's export, which is absent. The service's reader never answers an error, so that clause waits on
  INFRA-8633.
- `envoy_marks_start_guard_failing{last_answer}` is one replica sample: the maximum of the owned partitions'
  guards, and last_answer `refused` if any guard refused, `answered` if every one answered, `none` otherwise.
  The per-partition series (held, reconcile_held, ends lag) list only the partitions the replica runs.
- `envoy_marks_reconcile_held`: for each partition, each of the steps fence, planted_key and reconcile_put with
  key "" (1 while held), and each held key at 1. The label order is partition, step, key.
- The marks-on object is read at once and then every `objectReadEvery` (5 s) on the service's clock. The
  reader's own caching bounds storage reads to one per minute while absent and one per re-wake interval once
  found.
- Hooks are registered in Run only with Options.Marks set (Main's decision, above).
- The activation's rebuild reaches no part (2) call before the arm lists the partition (see the withdrawn control),
  so the bound row runs on a running replica.

## Where to resume
AbsenceBound (Main's addition, done): `service.Options.AbsenceBound` (test-only, zero for protocol.AbsenceLimit,
negative refused by check) → `scan.Config.AbsenceBound` → `protocol.Config.AbsenceBound` (negative refused by
protocol.New) in both core constructions (scan/partition.go). `protocol/absence.go` compares both absence checks
(release read beside a standing mark, retirement owed) with `p.absenceBound()`. Docs in absence.go and
scan/routed.go name the bound. Test: TestTheAbsenceClockDecidesEachCase gained the row "a configured bound of 3
seconds owes the retirement at that bound and not before" (rows now take a `cfg`). Red before the change:
`absence_live_test.go:159: the ticks owe retirements [], want ["3s names 1"]`. PASS after, with
TestAMarkedSessionsContextsNeverRetireForAbsence, TestAbsenceCountsFromTheLaterOfEndAndPresence,
TestALateContextOfAnEndedBindingGoesByAbsence and TestAQueuedAbsenceRetirementIsOwedOnlyWhileItsReleaseStands
all passing by name (`ok … protocol 0.100s`). Control `mm-service-absence-bound-ignored` (absenceBound answers
AbsenceLimit) proven in the scratch copy and reversed: the same failing line. MmVmail told. The vet of
protocol, scan and service: no output (clean). TestAnOwnerRequestsTheRetirementOfAContextAbsentPastTheLimit (scan):
`ok … scan 12.999s`.
Part (11) landed (stage-b 5043396c merged), and TestTheMoveBackSubscriptionChecksTheSender runs without its skip
(Main's ruling) against part (11)'s subscription (`service/moveback.go`'s moveBack, which calls CheckMoveBackSender
and answers a refused request with an empty body). Its first run failed on my own row: a planted
Nats-Request-Info from the operator's own connection passed the check, since the request really came from the
operator (the server's own request info names it). The row was wrong, so it now plants the header from the
forger's connection (`agent/forger`). PASS 6.99s. New control `mm-service-moveback-no-sender-check` (moveBack hands
every request to the handler) proven in the scratch copy and reversed:
`marks_waiting_live_test.go:53: a CLIENTS client outside operator/: retire of ses_moveback_sender_0 is answered
{Retire:not_done Error:}, want no retire answer` and `:58: … published 1 retirement requests …`.
TestTheLagSeriesShareThePartitionLabel keeps its skip until INFRA-8633's lag gauge lands.
TestAMarkDuringTheGateHoldsNoCopy (new, `service/marks_gate_live_test.go`): marks-identity and marks-reconciled are
re-planted naming an earlier marks identity, so the start meets a new identity, and the reconcile is held through
LagReadHooks.BeforeMarkcopyListing. While the gate answers Held: the mark gets no answer (refused: full would also
pass), the marked session's mail and the other session's are each copied, and the checkpoint passes both. Once the
reconcile is let go, the gate answers On and the owner's retry is answered applied. PASS 12.06s. Its control
`mm-service-gate-holds-copies` (a mark decided under the shut gate holds its session from P) is proven in the
scratch copy and reversed: `marks_gate_live_test.go:76: testwait: TestAMarkDuringTheGateHoldsNoCopy: gave up waiting
for both sessions' copies under the gate …; last read: [[] [13]]` (121.30s, a wait to the deadline).
Step 3, started: TestAnUnavailableMarksStoreStopsNoPartition (scan/marks_put_live_test.go, mm-apply's file, Main
cleared it) is now two rows: "part (2) played at once" (the former body) and "part (2) bound as the service binds
it" (MarksLoopConfig.Bind answering the partition itself, Config.BatchBoundReached routed to it, Batch 3; the
seam-calls check only in the first row). PASS 22.53s (rows 13.37s and 9.16s). No named control for the new row
and no separate red: with part (2) bound but no bound routing, the marks never settle, which is
mm-service-bound-unrouted's failure in the service test. Remaining in step 3: TestTheCheckpointNeverPassesAnUnwrittenMark
(control mm-vcopy-checkpoint-past-mark), TestAPendingMarkHoldsTheCheckpointNotTheCopies,
TestTheCheckpointStaysBelowAPendingMark with the CR36 row (mm-vcopy-cr36-hold-past-bound),
TestTheEndsFrontierTakesTheLowestHeldSource (mm-vlongstop-skip-held-at-start, -skip-held-later),
TestAMarkWritePendingPastTheBoundHoldsEnds (mm-vlongstop-no-markpending-hold), the held-source row of
TestAFailedOwedReadTakesTheLastAnsweredRead, and the replay rows of the four tests named in step 3 below. Then step
5. The changelog fragment should also name service.Options.AbsenceBound (test-only).

mm-vlongstop-label-form is proven (scratch, reversed): `marks_series_live_test.go:95: testwait:
TestTheServiceServesEveryMarkSeries/under_none,_from_the_start: gave up waiting for each partition's series at 0
and its ends lag served …; last read: [envoy_marks_ends_lag_seconds of partition 0 not served …]` (273.62s, a wait
to the deadline). State at the stop (~06:4xZ): vet clean on service and scan; gofmt clean. Passing in the shared tree:
TestMarksTestHooksReachEachPartition PASS 9.95s; TestTheStandingMarkHookListsEveryStandingMark PASS 27.66s (rows
12.97s, 14.68s; reader on the published snapshot); TestTheServiceServesEveryMarkSeries PASS 38.60s (rows: under
none with 11 partitions 23.52s, near the 25 s rule; named object 15.09s). Their red is through controls only
(mm-vlongstop-label-form for the series test); the standing-mark and test-hooks tests have no named control and
no separate red yet. mm-vmail-apply-while-off is proven (scratch, reversed): row "the setting off" failed with
`marks_step_live_test.go:255: … gave up waiting for fan-out's answer to the mark … of ses_off_0`; the other rows
then ran out of the binary's 300 s deadline. The proof of mm-vlongstop-label-form is running (log
`mmservice.0533/prove-mm-vlongstop-label-form.log`). Someone renamed service/moveback.go to moveback_handler.go (and
its test) in the shared tree; my scratch copy now syncs with --delete. Changelog: the only INFRA-9512 fan-out
fragment (gate-frontier) covers wire records, not the service, so it does not fit. A new fragment is needed:
ENVOY_FANOUT_MARKS takes on, ENVOY_MARKS_ON_OBJECT and ENVOY_FANOUT_OWNER_LANES rows, the nine mark series and
testdata/served-series.txt, the four hooks registered by the service with Options.Marks, and
service.ProgramOptions.
1. Read prove-mm-vmail-apply-while-off.log and record its failing line. Run, one at a time:
   TestTheServiceServesEveryMarkSeries, TestTheStandingMarkHookListsEveryStandingMark (its reader now reads the
   published snapshot), and TestMarksTestHooksReachEachPartition (new file `marks_testhooks_live_test.go`, written,
   not yet vetted or run). Fix what fails, then prove mm-vlongstop-label-form with
   `ctl.sh prove mm-vlongstop-label-form ./internal/fanout/service/ '^TestTheServiceServesEveryMarkSeries$/^under_none'`
   after `ctl.sh sync`. The scan rows that read MarkStats().Standing (marks_stats_live_test.go) should pass
   unchanged, since MarkStats is unchanged; run TestTheStandingCountCountsStandingRecordsAlone once to confirm.
2. Write TestAMarkDuringTheGateHoldsNoCopy (service). Shut the gate by re-planting marks-identity and
   marks-reconciled with an earlier marks identity, and hold the reconcile through
   LagReadHooks.BeforeMarkcopyListing. While it is held, a mark gets no answer (or refused: full), both sessions'
   copies are stored and the checkpoint advances; once the reconcile is released, the owner's retry is answered.
   Then write its control "a gate that holds the marked session's copies" and prove it.
3. The scan rows with part (2) bound through `MarksLoopConfig.Bind`, in a new scan test file:
   TestTheCheckpointNeverPassesAnUnwrittenMark (control mm-vcopy-checkpoint-past-mark),
   TestAPendingMarkHoldsTheCheckpointNotTheCopies, TestTheCheckpointStaysBelowAPendingMark with the CR36 row
   (mm-vcopy-cr36-hold-past-bound), TestTheEndsFrontierTakesTheLowestHeldSource (mm-vlongstop-skip-held-at-start,
   -skip-held-later), TestAMarkWritePendingPastTheBoundHoldsEnds (mm-vlongstop-no-markpending-hold), and the
   held-source row of TestAFailedOwedReadTakesTheLastAnsweredRead. Main allows the rows in the existing files of
   finished blocks: the replay rows of TestACrashBetweenCopyAndRecordReplaysTheMark,
   TestACopyNewerThanItsRecordIsWrittenBackAtAPlainStart, TestATakeoverDuringAMoveBackFencesTheDeposedWrite and
   TestTheAnswerNamesTheLastCopyAfterATakeover, and the real-checkpoint row of
   TestAnUnavailableMarksStoreStopsNoPartition. Re-read each file just before editing it.
4. Stand-in proofs of the two skipped tests in the scratch copy. For the sender test, drop the skip and start a
   responder on envoy.fanout.v1.moveback that calls MoveBackHandler without the sender check: the test must fail.
   The lag test must fail on the absent gauge.
5. Write a changelog entry `packages/envoy/.changes/unreleased/INFRA-9512-fanout-service-marks-Added-<ts>.yaml`, run
   the full `git apply --check` sweep over controls/, and a final vet and gofmt. Gazelle is the caller's job: new
   files marks.go and marks_series.go, six test files (marks_rig, marks_hooks, marks_series, marks_standing,
   marks_waiting, marks_testhooks), and testdata/served-series.txt (BUILD already has `data` and `exports_files`);
   deps gain marksobject, nativeaccounts, clock/clocktest and google.golang.org/api/option.

# Second worker (MmServiceB)

Started ~06:45Z from the state above ("Remaining in step 3", then step 5).

## Decisions (MmServiceB)
- INFRA-8633's part (8) (the owner's checkpoint commits writing `lowest_held_stream_id`/`lowest_held_seq`) is in
  neither this tree nor origin/legion/INFRA-8633.stage-b (`git grep 'LowestHeldSeq\s*='` finds only a test plant in
  store/oldest_owed_live_test.go). Main's ruling (b), ~06:50Z: plant the earlier owner's checkpoint with the pair,
  as store/oldest_owed_live_test.go plants it, for the at-start row of TestTheEndsFrontierTakesTheLowestHeldSource
  and the takeover held-source row of TestAFailedOwedReadTakesTheLastAnsweredRead, and prove
  mm-vlongstop-skip-held-at-start against them; write the row "a hold that begins later while fan-out runs" and
  its control mm-vlongstop-skip-held-later, compile them, and skip that row unconditionally naming part (8). Each
  planted row's doc comment says the plant stands for part (8)'s write. Main asks INFRA-8633 when part (8) lands.

## Where to resume (MmServiceB)
Writing the scan rows (new file scan/marks_bound_live_test.go and the frontier rows).

### Progress (MmServiceB, ~07:25Z)
- New `scan/marks_bound_live_test.go`: helpers `boundConfig` (Bind answers the partition itself;
  Config.BatchBoundReached routed to it), `heldMarks`, `checkpointWatch.requireBelowFor`,
  `crashedHeldBelow`, `restartHoldingReplay`, `requireReplayed`; tests
  TestTheCheckpointNeverPassesAnUnwrittenMark PASS 8.24s, TestAPendingMarkHoldsTheCheckpointNotTheCopies PASS 8.49s,
  TestTheCheckpointStaysBelowAPendingMark PASS 23.95s (rows "at the batch bound" 9.04s, CR36 "a mark decided before
  a new identity's gate shuts" 14.91s), TestAMarkWritePendingPastTheBoundHoldsEnds PASS 4.52s (fake clock, so R7's
  periodic read finds nothing owed before the mark).
- `scan/marks_put_live_test.go`: the bound row of TestAnUnavailableMarksStoreStopsNoPartition now uses boundConfig.
- New `scan/marks_frontier_held_live_test.go` (plantLowestHeld, heldBelowCheckpoint,
  TestTheEndsFrontierTakesTheLowestHeldSource: "at an activation" planted, "at a hold that begins later while
  fan-out runs" skipped on part (8)); held-source row added to TestAFailedOwedReadTakesTheLastAnsweredRead.
- Replay rows written: TestACrashBetweenCopyAndRecordReplaysTheMark ("the replay at P, part (2) bound as the service
  binds it"), TestACopyNewerThanItsRecordIsWrittenBackAtAPlainStart (now two subtests; new "a raise's replay at P").
- Controls written (not yet proven): mm-vcopy-checkpoint-past-mark, mm-service-pending-holds-copies,
  mm-vcopy-cr36-hold-past-bound, mm-service-bound-holds-checkpoint, mm-vlongstop-no-markpending-hold,
  mm-vlongstop-skip-held-at-start, mm-vlongstop-skip-held-later.
- Found while writing: with part (2) bound, a pending mark keeps `settled` below its P, and `answerable` waits for
  `settled >= P` of every later mark, so another session's mark is not answered until the first one's write settles
  or the batch bound (a first draft of TestTheCheckpointNeverPassesAnUnwrittenMark waited 110 s for one). The spec's
  answer rule says "stored every copy below P"; copies are stored, only `settled` waits. Not changed (no row of the
  block proves it wrong); reported to Main.
- Partition 0's authority pass stores a source each 500 ms in the rig, which fills a small batch window; the bound
  rows set Authority.PassEvery to an hour.

### State at the stop (MmServiceB, ~07:40Z, request budget reached)
Passing on the shared tree, by name, `-tags natslive -parallel 1 -count=1 -p 2`:
- TestTheCheckpointNeverPassesAnUnwrittenMark PASS 8.24s; TestAPendingMarkHoldsTheCheckpointNotTheCopies PASS 8.49s
- TestTheCheckpointStaysBelowAPendingMark PASS 23.95s (rows 9.04s / 14.91s; whole test near the 25 s rule, rows well under)
- TestAMarkWritePendingPastTheBoundHoldsEnds PASS 4.52s
- TestTheEndsFrontierTakesTheLowestHeldSource PASS 4.07s ("at an activation" 4.07s; "at a hold that begins later
  while fan-out runs" SKIP: "waits on INFRA-8633's part (8): the owner's checkpoint commits writing
  lowest_held_stream_id and lowest_held_seq")
- TestAFailedOwedReadTakesTheLastAnsweredRead/a_held_source_taken_over_from_the_earlier_owner PASS 6.73s (the four
  older rows PASS 3.84-3.97s in the same run)
- TestACrashBetweenCopyAndRecordReplaysTheMark/the_replay_at_P,_part_(2)_bound_as_the_service_binds_it PASS 10.58s
- TestACopyNewerThanItsRecordIsWrittenBackAtAPlainStart/a_raise's_replay_at_P,_part_(2)_bound_as_the_service_binds_it
  PASS 10.82s
`go -C packages/envoy vet -tags natslive -p 2 ./internal/fanout/scan/`: clean. `gofmt -l` on my seven scan files:
empty.

Decision taken under Main's ruling (b): the takeover held-source row cannot read the planted pair through its last
answered read, because the new owner's Start commits its first checkpoint (without the pair: no part (8)) before
its acquisition read. The row therefore fails the new owner's stored-time reads from just after its activation's
read (the one that counted from the planted checkpoint), so that read is the last that answers; its doc comment says
so. The red for it is through mm-vlongstop-skip-held-at-start (not yet proven).

Written, not yet run: TestTheAnswerNamesTheLastCopyAfterATakeover is now two subtests, "a takeover" (the former body,
unchanged but for the shared `lastCopies` helper) and "a restart's replay at P, part (2) bound as the service binds
it" (walks back past later copies to each context's last copy below P). It vets clean.

## Where to resume (MmServiceB)
1. Run TestTheAnswerNamesTheLastCopyAfterATakeover (both rows), and the first row of
   TestACopyNewerThanItsRecordIsWrittenBackAtAPlainStart ("a create and a raise an earlier term wrote", re-indented
   only) and the older rows of TestACrashBetweenCopyAndRecordReplaysTheMark and TestAnUnavailableMarksStoreStopsNoPartition
   (its bound row now uses boundConfig).
2. Write the moveback replay rows in TestATakeoverDuringAMoveBackFencesTheDeposedWrite
   (scan/marks_moveback_restart_live_test.go), with the helpers already in marks_bound_live_test.go (boundOwner,
   deposedBelow, startHoldingReplay with holder "fanout-b" on a shortLiveness world, no retire step so the replay
   decides): (a) a deposed create: replay answers not_owner, record ended (m) N 1 version 1, the create released
   after the checkpoint passed P is refused (requireUnchanged); (b) a standing record: DropRecordAnswers(sid, many)
   so the record N 1 lands while part (2) keeps the checkpoint below P, then the replay ends it (m) first
   (requireEndedAt(sid,1,2,0)) and answers not_owner; (c) a deposed retake of a kept ended record (markAnswered N 1,
   putOwnerEnd case a, HoldRecordWrite retake N 2): ended (m) at kept.Version+1, retake refused. Update the test's
   doc comment.
3. Write mm-service-answer-newest-copy (scratch copy `mmserviceB.FxSx/work/anc.marks_apply.go` holds the edit:
   lastBelow answers the newest copy with no walk); header h-*.txt then `mk.sh`.
4. Prove each control in the scratch copy (`mmserviceB.FxSx/prove.sh sync`, then `prove.sh <name> '<regex>'`; the
   script reverses the patch): mm-vcopy-checkpoint-past-mark (also show it failing the replay rows: its header names
   only TestTheCheckpointNeverPassesAnUnwrittenMark now; add the replay rows once seen failing),
   mm-service-pending-holds-copies, mm-vcopy-cr36-hold-past-bound, mm-service-bound-holds-checkpoint,
   mm-vlongstop-no-markpending-hold, mm-vlongstop-skip-held-at-start (both rows), mm-vcopy-copy-forward-at-restart
   and mm-vcopy-ignore-copy against the raise and crash replay rows, mm-service-answer-newest-copy.
   mm-vlongstop-skip-held-later is written and applies but its row skips on part (8): list it as unproven.
5. Re-cut the six controls Main listed (end-hook-before-heads-view, mm-apply-absence-retry-unchecked,
   mm-service-hook-after-activation, mm-vmail-retire-absent, mm-vmail-views-after-tick, source-check-unwired), keep
   each header, show each failing its header's command in the scratch copy, reverse.
6. Step 5: `git apply --check` over every controls/*.patch, `go vet -tags natslive -p 2` on scan and service, gofmt.
7. Changelog (beyond the first worker's list): the scan rows need no entry; the new controls and the part (8) skips
   are internal. Nothing user-facing added by MmServiceB.

Files changed by MmServiceB (all `packages/envoy/internal/fanout/`): scan/marks_bound_live_test.go (new),
scan/marks_frontier_held_live_test.go (new), scan/marks_frontier_failedread_live_test.go (row + doc),
scan/marks_put_live_test.go (boundConfig in the bound row; sync/atomic import dropped),
scan/marks_restore_crash_live_test.go (row + doc), scan/marks_restore_live_test.go (two subtests + doc),
scan/marks_answer_live_test.go (two subtests + doc); controls/ (new): mm-vcopy-checkpoint-past-mark,
mm-service-pending-holds-copies, mm-vcopy-cr36-hold-past-bound, mm-service-bound-holds-checkpoint,
mm-vlongstop-no-markpending-hold, mm-vlongstop-skip-held-at-start, mm-vlongstop-skip-held-later (each passes
`git apply --check` on the shared tree). No production code changed. Gazelle: two new scan test files.
Scratch: /legion/scratch/tmp/impl9512/mmserviceB.FxSx (repo copy, work/ copies, mk.sh, prove.sh, logs).

### Continued (MmServiceB, from ~07:45Z, after Main's go-ahead)
- Main accepted departure (b) as written in the held-source row's doc comment.
- Main added a row (architect's condition on the coupling): TestAPendingMarkHoldsNoOtherSessionPastTheBatchBound
  (scan/marks_bound_live_test.go): A's record put held with no outcome, B's copy below P_B stored, B's mark answered
  applied naming that copy within 3 s of the checkpoint passing the batch bound of 4 sources, A still pending with no
  record. Control mm-service-other-waits-for-pending (answerable waits for every earlier pending mark of another
  session) written; proof pending.
- crashedHeldBelow now takes the session's contexts and a count of sources stored before the mark (the answer row's
  first draft hung: mail published before the owner ran was decided before ctx 2's registration source arrived).
- Moveback replay rows written in TestATakeoverDuringAMoveBackFencesTheDeposedWrite: "the replay at P decides a
  deposed create / a standing record / a deposed retake of a kept ended record, part (2) bound as the service binds
  it" (no retire step; replay held until the takeover's reconcile settled the session). Not yet run.
- Control mm-service-answer-newest-copy written (answer row). Re-cuts written, each `git apply --check` ok on the
  shared tree, headers kept: end-hook-before-heads-view (scan/hold.go), mm-apply-absence-retry-unchecked
  (scan/marks_absence.go), mm-service-hook-after-activation (service/service.go: registration moved after
  hooks.freeze in run), mm-vmail-retire-absent (protocol/absence.go, now p.absenceBound()), mm-vmail-views-after-tick
  and source-check-unwired (scan/partition.go, now with AbsenceBound in the core config). Proofs pending.
- Step 1 done (~07:55Z): TestTheAnswerNamesTheLastCopyAfterATakeover PASS 21.04s (a takeover 10.78s; a restart's
  replay at P 10.26s) after two fixes in the test (crashedHeldBelow registers every context before its mail;
  lastCopies waits for at least i+1 copies, since awaitMailboxCopies waits for an exact count);
  TestAPendingMarkHoldsNoOtherSessionPastTheBatchBound PASS 6.36s; TestAnUnavailableMarksStoreStopsNoPartition PASS
  18.50s (9.87s / 8.63s); TestACopyNewerThanItsRecordIsWrittenBackAtAPlainStart PASS 23.15s (10.13s / 13.01s);
  TestACrashBetweenCopyAndRecordReplaysTheMark PASS 58.99s (16.31s / 15.59s / replay row 27.10s on a loaded pod,
  10.58s alone earlier: to re-measure).
- Step 2 done (~08:00Z): TestATakeoverDuringAMoveBackFencesTheDeposedWrite's new rows: deposed create PASS 7.36s,
  standing record PASS 7.71s, deposed retake PASS 8.99s. Departure, Main told: the retake row asserts the record
  ended (m) at kept.Version+1 and the deposed retake refused, but no answer: B's replay of the written-back retake
  ends the record and sends no answer to the mark's publication id (the lane holds only the N 1 applied answer over
  8 s), while the create's and the standing record's replays answer not_owner. The block's text for the retake
  variant asks only "refused, the record ended m at the revision read". No production change.
- Main (~08:05Z): the unanswered retake is a defect ("each refused" covers the answer). The retake row now also
  requires refused: not_owner for the retake's publication id within 5 s of the record ending (m); ApplyFix fixes the
  mark step and tells me; the row is re-run then. Its failing line before the fix: see below once run.
- Retake row with the not_owner requirement: PASS 9.92s, then 3 of 3 with -count=3 (8.21/8.13/8.10s), no production
  change. deposedBelow now copies a later source and checks the checkpoint below P for 1.5 s before deposing (the
  single read let the moveback rows pass under mm-vcopy-checkpoint-past-mark). The one unanswered run deposed A right
  after the hold; reported to Main as a probable timing race in the mark step (the replay ended the record with its
  own publication id and stored no answer for over 60 s). No failing line under the current helper.
- mm-vcopy-checkpoint-past-mark PROVEN (scratch copy, reversed):
  `marks_bound_live_test.go:192: while the mark's record put is held: a checkpoint at 14 landed, at or past the mark's
  source 9`; replay rows: `marks_restore_crash_live_test.go:117: while the crashing owner's record put is held: a
  checkpoint at 13 landed, at or past the mark's source 9`, `marks_restore_live_test.go:118: …13…9`,
  `marks_answer_live_test.go:126: …18…15`. The moveback rows passed under it before deposedBelow was strengthened;
  re-proof pending.
- mm-vcopy-checkpoint-past-mark against the moveback rows (header now names every replay row; scratch, reversed):
  `marks_moveback_restart_live_test.go:649/669/692: while the deposed owner's mark write is unsettled: a checkpoint
  at 11 landed, at or past the mark's source 8` (create, standing; retake 18/14).
- mm-vlongstop-no-markpending-hold PROVEN: `marks_bound_live_test.go:434: the commit past the mark's source 11 with
  its put held carries the frontier 0001-01-01 00:00:00 +0000 UTC, want the nothing-owed read's server time … less
  twice the bound …`.
- mm-vlongstop-skip-held-at-start PROVEN: `marks_frontier_held_live_test.go:68: the activation's frontier is
  …08:02:47.840… (set true), want the stored time …08:02:47.749… of the lowest held source 3`;
  `marks_frontier_failedread_live_test.go:176: the new owner's last answered read is {… Seq:5 …}, want the held source
  3 owed`.
- mm-service-other-waits-for-pending PROVEN: `marks_bound_live_test.go:280: 3 s after the checkpoint passed the batch
  bound of 4 sources the mark 1c3e… of ses_bound_answered_0 has no answer, want it answered while ses_bound_held_0
  stays pending`.
- mm-service-answer-newest-copy PROVEN: `marks_answer_live_test.go:130: the replay at P is answered &{P:15
  Contexts:[{… LastBelowP:13 …} {… LastBelowP:14 …}]}, want applied with each context's last copy below P [{…
  LastBelowP:8 …} {… LastBelowP:9 …}]`.
- Existing mm-vcopy-copy-forward-at-restart fails the raise replay row: `marks_restore_live_test.go:121: once the
  restart's reconcile settled the session the copy is {Record:… Pending:<nil> …}, want the record of N 1 holding the
  raise of N 2 as pending`. Existing mm-vcopy-ignore-copy fails the crash replay row:
  `marks_restore_crash_live_test.go:120: … the copy is {Record:… Prior:… Pending:<nil> …}, want the prior tombstone
  holding the create of N 2 as pending`. (Both reversed; headers unchanged, they name the whole tests.)
- mm-service-pending-holds-copies PROVEN: `marks_bound_live_test.go:229: testwait: TestAPendingMarkHoldsTheCheckpointNotTheCopies:
  gave up waiting for the copies in ses_pending_other_0/…'s mailbox to number 1 …; last read: []` (68.26s, a wait to
  the deadline).
- mm-vcopy-cr36-hold-past-bound PROVEN: `marks_bound_live_test.go:379: testwait: …/a_mark_decided_before_a_new_identity's_gate_shuts:
  gave up waiting for partition 0's checkpoint to pass 14 …; last read: 10` (69.53s).
- mm-service-bound-holds-checkpoint PROVEN: `marks_bound_live_test.go:337: testwait: …/at_the_batch_bound: gave up
  waiting for partition 0's checkpoint to pass 14 …; last read: 10` (68.72s).
- mm-vlongstop-skip-held-later: applies; its row SKIPs ("waits on INFRA-8633's part (8) …"), so it cannot fail yet:
  UNPROVEN until part (8) lands.
- Re-cut mm-vmail-retire-absent PROVEN: `marks_live_test.go:201: the ticks owe retirements ["ses_a/c1@72h0m0s"
  "ses_b/c2@72h0m0s"], want ["ses_b/c2@72h0m0s"]` and `:231` (protocol, both rows).
- Re-cut mm-apply-absence-retry-unchecked PROVEN: `marks_absence_live_test.go:450: once room freed the owner sent 19
  retirement requests, want none: the core no longer owes the context's`.
- Re-cut mm-vmail-views-after-tick: applies, but TestATakeoverLoadsTheViewsBeforeAnyTickCounts PASSES under it (both
  rows, 9.78s / 13.44s). Its failing line at mm-apply-2's time was `marks_views_live_test.go:75: … requested 1
  retirements …`. Since then mm-restore's activation hold also holds absence: absenceHeld (marks_restore.go) holds a
  session the reconcile has not settled, and the test's refusal of the markcopy.* STREAM.INFO refuses the reconcile's
  listing as well as loadViews, so the core's own guard is no longer the only one the test meets. Asked Main.
- Re-cut source-check-unwired PROVEN: `scan_live_test.go:1428: once the owner copied the mail naming agent: the
  mailbox of ses_forged_0 in 1 holds copies of the sources [8 9], want [9]` and `router_live_test.go:747: … [8 9],
  want [9]`.
- mm-vmail-views-after-tick, Main's (c): the test already refused only loadViews (storage connection; the reconcile
  reads on the pinned connection, a proxy of its own). A scratch-only print in absenceDue showed why the control
  passed: the start's reconcile settles the session and sets its Standing view on the core through the hand-off, so
  the core decided a release read, not a retirement, with no views loaded. The test now also holds the start's
  reconcile before it reads the session (MarksHooks.BeforeReconcileSession) while the views' load is refused, and
  releases both together; both rows' assertions kept. PASS 17.09s (8.53s / 8.52s) on the shared tree.
- mm-vmail-views-after-tick PROVEN against the changed test (scratch, reversed): `marks_views_live_test.go:83: before
  its views loaded the new owner requested 1 retirements of the marked context, want none` (both rows).
- Re-cut mm-service-hook-after-activation PROVEN: `marks_hooks_live_test.go:62: with ENVOY_FANOUT_MARKS on false the
  test's RegisterStandingMark answered <nil>, want ErrHookRegistered for a second registration`.
- Re-cut end-hook-before-heads-view PROVEN: `moveback_live_test.go:159: the first retire: replica-b's retire-end hook
  was called with {sid:ses_moving_0 routine:true retired:false}, want it called for ses_moving_0 on partition 1's
  goroutine once its heads view holds the session retired`.
- Crash replay row re-measured alone: PASS 9.84s (27.10s earlier was pod load).
- Moveback rows after the 08:23Z edits of scan/marks_apply.go and marks_loop.go (ApplyFix, I take it): PASS 31.27s
  (create 14.46s, standing 7.76s, retake 9.05s, its not_owner check included).
- Step 6 (~08:27Z): `git apply --check` over all 919 patches in controls/: 916 apply. Three do not, none mine or on
  Main's list of six: catchup-crossing-extra-subject and catchup-threshold-dropped (internal/nativeaccounts/
  nativeaccounts.go, changed 07:00Z), mm-vowner-bad-publication-writes (scan/marks_apply.go, changed 08:23Z by the
  mark-step fix). `go -C packages/envoy vet -tags natslive -p 2 ./internal/fanout/scan/ ./internal/fanout/service/`:
  rc 0, no output. `gofmt -l` on my nine scan test files: empty.

## Where to resume (MmServiceB, final, ~08:28Z)
Done: every scan row of the block with part (2) bound, Main's added row, every control proven and reversed but
mm-vlongstop-skip-held-later (its row skips on part (8)), the six re-cuts proven, the sweep, vet and gofmt.
Open, not mine to do:
1. INFRA-8633's part (8): when it lands, un-skip "at a hold that begins later while fan-out runs" in
   TestTheEndsFrontierTakesTheLowestHeldSource and prove mm-vlongstop-skip-held-later; the two planted rows can then
   drop plantLowestHeld (and the held-source row its read failure after the activation's read).
2. Re-cut the three patches above that the sweep found not applying (rig and mark-step owners).
3. The retake row's not_owner check now passes; if ApplyFix's fix lands later, re-run
   `-run '^TestATakeoverDuringAMoveBackFencesTheDeposedWrite$/^the_replay_at_P'`.
4. Gazelle: new scan test files marks_bound_live_test.go and marks_frontier_held_live_test.go.
5. Changelog: nothing beyond the first worker's list (test rows and controls only; no production change by
   MmServiceB).

Files changed by MmServiceB (packages/envoy/internal/fanout/): scan/marks_bound_live_test.go (new),
scan/marks_frontier_held_live_test.go (new), scan/marks_frontier_failedread_live_test.go, scan/marks_put_live_test.go,
scan/marks_restore_crash_live_test.go, scan/marks_restore_live_test.go, scan/marks_answer_live_test.go,
scan/marks_moveback_restart_live_test.go, scan/marks_views_live_test.go; controls (new): mm-vcopy-checkpoint-past-mark,
mm-service-pending-holds-copies, mm-vcopy-cr36-hold-past-bound, mm-service-bound-holds-checkpoint,
mm-vlongstop-no-markpending-hold, mm-vlongstop-skip-held-at-start, mm-vlongstop-skip-held-later,
mm-service-other-waits-for-pending, mm-service-answer-newest-copy; controls (re-cut, headers kept):
end-hook-before-heads-view, mm-apply-absence-retry-unchecked, mm-service-hook-after-activation,
mm-vmail-retire-absent, mm-vmail-views-after-tick, source-check-unwired.
- After ApplyFix's fix (scan/marks_apply.go stepMark/stepDeferred, marks_loop.go serveMarks): the retake row
  PASS twice with -count=2 (8.89s / 14.05s) on the shared tree. The old single-read deposedBelow run (the race) was
  not repeated: stopped for the pod replacement at 08:49Z.

## Where to resume (MmServiceB, at the stop for the pod replacement)
Everything of the block is in the shared tree (see the file list above); nothing is half-written. The scratch copy
(/legion/scratch/tmp/impl9512/mmserviceB.FxSx) holds only proofs' logs and helper scripts; no tree file lives there
alone. No remote run was started. Optional, if wanted: re-run the retake row with the old single-read deposedBelow
(check the checkpoint once, then close the connection) to confirm ApplyFix's fix closes the race.
