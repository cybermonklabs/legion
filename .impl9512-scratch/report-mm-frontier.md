# Report: block mm-frontier (INFRA-9512), worker MmFrontier

Status: block built, its tests passing by name and its controls proven (~06:05Z); open items at the end (shared-tree
vet blocked by another worker's half-written line; Bazel target and Gazelle are Main's). Started 2026-12-25 ~03:00Z.
Plan v62 block text read (only its first paragraph differs from blocks/mm-frontier.md v60: start now against the R7
seams, no copy of R7's rule).

## Files

New (mine):
- `packages/envoy/internal/fanout/marks/frontier.go`: `EndsFrontier` (`Observe`, `Set`, `SetEarliest`, `Move`,
  `Resume`, `At`, `KeptMove`), `OwedReading` (`NoAnsweredRead` | `OwedAnswer` | `NothingOwedAnswer`), `OwedTime`.
  `EarliestFrontierAt` was already in `marks/marks.go` (mm-wire); used as is.
- `packages/envoy/internal/fanout/marks/frontier_test.go`: `TestEndsFrontierTable`.
- `packages/envoy/listenerwire/fanout_frontier_test.go`: `TestTheEarliestFrontierRoundTrips` (plain).
- `packages/envoy/internal/fanout/scan/marks_frontier.go`: `frontierState`, `holdsEnds`, `EndsFrontierAt`,
  `observeFrontier` (after each drain), `observeAtCommit` (in `commitProgress`, no I/O), `owedFrontier`
  (at-once read through `ReadOwedNow`), `frontierFromMemory` (through `LastOwedRead` + `marks.OwedTime` with
  `2*contracts.ClockSkewBound`, else `SetEarliest`), `owedCheckpoint`, `activateFrontier`, `moveFrontier`
  (kept move through `StoredTimeAt` after each answered R7 periodic read), `noteView`, `noteEndCWait`,
  `serveEndCWait`, `noteMarkState`, `endsLag`.
- `packages/envoy/internal/fanout/scan/export_frontier_test.go` (package scan test exports).
- `packages/envoy/internal/fanout/scan/marks_frontier_rig_live_test.go` (helpers; the checkpoint watch drops a
  write of the value already there, the takeover's witness rewrite), and the tests:
  `marks_frontier_predicate_live_test.go`, `marks_frontier_rides_live_test.go`, `marks_frontier_clear_live_test.go`,
  `marks_frontier_failedread_live_test.go`, `marks_frontier_move_live_test.go`, `marks_frontier_lag_live_test.go`,
  `marks_frontier_storage_live_test.go`, `marks_frontier_survives_live_test.go`,
  `marks_frontier_decision_live_test.go`, `marks_frontier_race_live_test.go`.
- `packages/envoy/internal/fanout/fanouttest/storedtime.go`: `StoredTimeFaults`, `Hook`, `FailStoredTimeReads`;
  `storedtime_live_test.go`: `TestFailStoredTimeReadsFailsOnlyThatReplicasReads`.
- `packages/envoy/internal/fanout/fanouttest/fill_marks.go`: `FillFanoutTo`.

Lines added in others' files (each re-read just before the edit):
- `scan/partition.go`: `p.activateFrontier(ctx, rec.Checkpoint)` in `Acquisition.Activate` after `p.seen, p.settled`
  (before the rebuild takes any source); `p.observeFrontier(ctx)` after `serveMarks()` in `Process`, `Run`,
  `decideNext`; in `commitProgress`: `p.observeAtCommit(through)`, `frontier, _ := p.marks.EndsFrontierAt()`, the
  skip condition gains `&& frontier.Equal(p.checkpoint.EndsFrontierAt)`, `checkpoint.EndsFrontierAt = frontier`,
  `p.marks.frontierLanded(checkpoint.EndsFrontierAt)` after a landed commit.
- `scan/routed.go`: `p.observeFrontier(ctx)` after `serveMarks()` in `Turn` and `CheckAbsence`.
- `scan/owed.go` (INFRA-8633's R7): `oldestOwed` reads `p.owedCheckpoint()` (the activation's recovered checkpoint
  until the owner's first commit, `p.checkpoint` after) instead of `p.checkpoint`; `readOwedIfDue` keeps its read
  and calls `p.moveFrontier(ctx, read, err)`.
- `scan/marks_loop.go`: `viewChange.endCWait`, `marksLoop.frontier`; `MarksOn` records the mark state's answer
  (`noteMarkState`); `serveMarks` serves `endCWait`; `setView` calls `noteView`.
- `scan/marks_stats.go`: `MarkStats.EndsLagSeconds`, `EndsLagExported`, `Partitions`.
- `scan/marks_ends.go` (MmEndsC agreed): four `l.noteEndCWait` lines in `applyEndC`.

## R7 seam call sites (for the gauge-equality row when INFRA-8633's gauge lands)

- `ReadOwedNow`: `scan/marks_frontier.go` `owedFrontier` (a hold begins at a drain or at the activation).
- `LastOwedRead`: `scan/marks_frontier.go` `owedReading` (the failed-read and no-I/O commit fallback).
- `StoredTimeAt`: `scan/marks_frontier.go` `moveFrontier` (the kept move).
- R7's own periodic read `readOwedIfDue` (`scan/owed.go`) now hands its result to `moveFrontier`.
- The frontier never computes the owed time itself: `owedCheckpoint` only chooses which committed checkpoint
  R7's `store.OldestOwedSeq` counts from before the owner's first commit.

## Peers

- MmEndsC: agreed I add the four `noteEndCWait` lines in `applyEndC`; done; every `controls/*.patch` naming
  `scan/marks_ends.go` still applies.
- MmRestoreE: the decision-time hold now exists (`holdUndecodable` in marks_restore.go, called from readMark on
  familyOwn): a running owner's decision over an undecodable `mark.<sid>` holds the session (markheld + held.<sid>,
  restoreChange{hold}), which `holdsEnds` reads through `restore.held` after the hand-off.
- MmZero: agreed I own the context-only re-cut of `mm-vmail-count-every-key`.

## Tests

| Test | Red seen | Pass |
| --- | --- | --- |
| TestEndsFrontierTable | build failure before the value; then through mm-vlongstop-hold-no-lag (`frontier_test.go:42: Observe(true) on an unset frontier does not ask for the owed time`) | PASS 0.00s |
| TestTheEarliestFrontierRoundTrips | passes on the tree (mm-wire built the codec); red through mm-vstorage-earliest-as-zero (`fanout_frontier_test.go:56: ... encodes to {...no ends_frontier_at...} want the committed vector`) and mm-vstorage-frontier-dropped-on-decode (`fanout_frontier_test.go:69: the committed vector decodes to the frontier 0001-01-01 00:00:00 +0000 UTC, want EarliestFrontierAt`) | PASS 0.00s |
| TestTheFrontierFollowsTheHoldPredicate, scripted row + "setting off" + "guard refused" rows | before wiring: `marks_frontier_predicate_live_test.go:94: the activation's hold, its listing held: the frontier is 0001-01-01 ... (set false) while holdsEnds answers true`; scripted row red through mm-vlongstop-move-on-partial-end (see Controls) | PASS (`ok ... scan 45.352s` for the three rows together, -parallel 1); scripted row alone 7.79s after it now takes every source while two holds stand |
| same, "a view set again from pending at a restart" | through mm-vlongstop-move-on-partial-end? no: this row is covered by the hold-no-lag fault class; written after the wiring | PASS 7.91s (17.28s on a loaded run; world start 6-29 s under load) |
| same, "a mark write pending past the batch bound, committed through commitDue" | written after the wiring; red through mm-vlongstop-no-markpending-hold is mm-service's | PASS 13.13s (30.30s once on a loaded pod: 29 s of it was world start) |
| same, "... through the routed arm's CommitIfFull" | as above | PASS 10.25s |
| same, "a write-back's pending view that retire's hook decides" | mm-frontier-predicate-misses-writeback: `marks_frontier_predicate_live_test.go:310: the written-back view alone: the committed checkpoint carries the frontier 0001-01-01 00:00:00 +0000 UTC, want 2026-12-25 03:47:41.654520983 +0000 UTC` | PASS 8.22s (27.43s once with a 2 s stand check, now 1 s) |
| same, "a live loss-mark head whose authority read is withheld beside own-retired heads" | mm-frontier-predicate-misses-unanswered: `marks_frontier_predicate_live_test.go:359: testwait: ... gave up waiting for a commit carrying the frontier while the authority read is withheld` | PASS 19.16s |
| TestTheEndsFrontierRidesEveryCheckpointCommit (gate, gate with the setting off, rebuild in place) | red through from-hold-start, from-process-start, off-clears, kept-branch-drops (see Controls) | PASS 23.12s / 19.76s / 12.12s |
| TestAClearedFrontierLandsWithoutANewSource | red through mm-frontier-clear-waits-for-source | PASS 7.76s |
| TestALaterHoldSetsAFreshFrontier | red through mm-vlongstop-activation-only | PASS 7.52s |
| TestAnEmptyStartTakesTheFirstSourceTheStreamHolds | (no named control beyond hold-no-lag) | PASS 6.95s |
| TestARefusedCommitKeepsTheFrontier | red through mm-vlongstop-drop-field-for-room, after the room calibration (see Controls) | PASS 12.51s |
| TestAFailedOwedReadTakesTheLastAnsweredRead (4 rows) | red through owed-from-memory, skip-last-read, skew-once | PASS 6.29 / 7.09 / 7.54 / 7.36s |
| TestTheEndsFrontierSurvivesARestartAndATakeover (6 rows) | red through restart-resets, set-at-find, sources-before-set | PASS 7.69 / 15.30 / 15.96 / 6.21 / 15.60 / 14.89s (the ninth-pass row first failed on the takeover's witness rewrite of the old checkpoint; the watch now drops a rewrite of the value already there) |
| TestAHoldBegunInADecisionReadsTheOwedTimeAtOnce (decision, derivation) | red through mm-frontier-decision-defers-read, both rows | PASS 9.17s / 16.03s (after dropping the derivation row's end (c) await, which made it 25.09s) |
| TestTheFrontierIsOwnedByThePartitionGoroutine | no control named; under `-race` (CGO_ENABLED=1) no `DATA RACE` | PASS 12.81s without -race; PASS 21.07s with -race |
| TestAFailedOwedReadWithNoAnsweredReadMovesOnce (4 rows) | red through move-to-current, move-across-identity, earliest-as-zero, earliest-left-out | PASS 29.21 / 24.30 / 14.02 / 20.77s in one run of the four on a loaded pod; the first row alone PASS 13.79s (its world start took 9.1 s of it; the 29 s was world start under load) |
| TestTheEndsLagSeriesCountsFromTheFrontier | no control of its own beyond hold-no-lag | PASS 7.46s |
| TestADeposedOwnersCommitLeavesTheFrontier | red through mm-vlongstop-deposed-clears | PASS 8.79s |
| TestFailStoredTimeReadsFailsOnlyThatReplicasReads (fanouttest) | no control named; red through a scratch-only fault in `storedtime.go` (one replica's fault fails every replica's reads; not kept): `storedtime_live_test.go:103: replica-b's StoredTimeAt answered 0, fanouttest: replica-b's stored-time read of partition 2 at 1 fails; want the source at 1`, `:106`, `:134` | PASS 7.26s |

## Controls

| Control | Test | Failing line |
| --- | --- | --- |
| mm-vlongstop-hold-no-lag | TestEndsFrontierTable | `frontier_test.go:42: Observe(true) on an unset frontier does not ask for the owed time` (proven in scratch copy, reversed) |
| mm-frontier-predicate-misses-writeback | predicate, retire row | `:310: the written-back view alone: the committed checkpoint carries the frontier 0001-01-01 ...` (scratch, reversed) |
| mm-frontier-predicate-misses-unanswered | predicate, unanswered row | `:359: gave up waiting for a commit carrying the frontier while the authority read is withheld` (scratch, reversed; 211 s, a testwait to the deadline) |
| mm-vlongstop-from-hold-start | rides, both gate rows | `marks_frontier_rides_live_test.go:81: the gate's frontier is 2026-12-25 04:52:36.93 ... want the stored time 2026-12-25 04:52:32.30 ... of the first source it deferred, 6` (scratch, reversed) |
| mm-vlongstop-from-process-start | rides, both gate rows | `:81: the gate's frontier is 2026-12-25 04:54:02.83 ... m=+0.095 (set true), want the stored time 2026-12-25 04:54:11.76 ... of the first source it deferred, 6` (scratch, reversed) |
| mm-frontier-off-clears | rides, gate row with ENVOY_FANOUT_MARKS off | `:81: the gate's frontier is 0001-01-01 00:00:00 +0000 UTC (set false), want the stored time ... of the first source it deferred, 6` (scratch, reversed) |
| mm-frontier-kept-branch-drops | rides, rebuild-in-place row | `:174: the rebuild's kept-branch commit is {... SourceSeq:6 ... EndsFrontierAt:0001-01-01 00:00:00 ...}` (scratch, reversed) |
| mm-frontier-clear-waits-for-source | TestAClearedFrontierLandsWithoutANewSource | `marks_frontier_clear_live_test.go:50: the commit once the hold ended, with no new source, is {... EndsFrontierAt:2026-...}` (scratch, reversed) |
| mm-vlongstop-activation-only | TestALaterHoldSetsAFreshFrontier | `marks_frontier_clear_live_test.go:76: a hold begun after the field was left out sets the frontier 0001-01-01 00:00:00 +0000 UTC (set false), want a fresh time ...` (scratch, reversed) |
| mm-vlongstop-move-on-partial-end | predicate, scripted row | `marks_frontier_predicate_live_test.go:117: the write-back's pending view alone: the frontier moved from 2026-12-25 05:00:58.75 ... to 2026-12-25 05:01:00.03 ... while a hold stood` (scratch, reversed; second proof, after the row change below) |
| mm-vlongstop-deposed-clears | TestADeposedOwnersCommitLeavesTheFrontier | `marks_frontier_lag_live_test.go:142: the deposed owner's commit without the field landed, want it refused by the owner-key condition` (scratch, reversed) |
| mm-vlongstop-owed-from-memory | TestAFailedOwedReadTakesTheLastAnsweredRead | `marks_frontier_failedread_live_test.go:90: the frontier is 2026-12-25 05:02:54.11 ..., want the nothing-owed read's server time ... less twice the bound, 2026-12-25 04:52:54.43 ...`; `:125: ... want the earliest time` (scratch, reversed) |
| mm-vlongstop-skip-last-read | TestAFailedOwedReadTakesTheLastAnsweredRead | `:90: the frontier is 0001-01-01 00:00:00.000000001 ..., want the nothing-owed read's server time ... less twice the bound`; `:146`, `:111` likewise (scratch, reversed) |
| mm-frontier-skew-once | failed-read test, first row | `:90: the frontier is 2026-12-25 05:00:09.31 ..., want the nothing-owed read's server time 2026-12-25 05:05:09.31 ... less twice the bound, 2026-12-25 04:55:09.31 ...` (scratch, reversed) |
| mm-frontier-decision-defers-read | TestAHoldBegunInADecisionReadsTheOwedTimeAtOnce, both rows | `marks_frontier_decision_live_test.go:79: the decision's hold set the frontier 2026-12-25 04:57:53.83 ..., want the stored time 2026-12-25 05:07:53.84 ... of the oldest owed source 6 from a fresh read, not the last answered read's ...`; `:138: the derivation's hold set the frontier ..., want a fresh read's, after the last answered read's ...` (scratch, reversed) |
| mm-vlongstop-restart-resets | TestTheEndsFrontierSurvivesARestartAndATakeover | `marks_frontier_survives_live_test.go:97: a restart during the hold: the frontier is 2026-12-25 05:09:12.43 ... (set true), want 2026-12-25 05:09:11.85 ...`; `:171`, `:119` likewise (scratch, reversed) |
| mm-vlongstop-drop-field-for-room | TestARefusedCommitKeepsTheFrontier | `marks_frontier_storage_live_test.go:161: a commit carrying the frontier landed with no room for it` (scratch, reversed; third proof, after the test change below) |
| mm-vlongstop-move-to-current | move-once test, first row | `marks_frontier_move_live_test.go:153: once a read under the same identity answered: the frontier is 2026-12-25 05:32:09.83 ... (set true), want 2026-12-25 05:32:09.47 ...` (scratch, reversed) |
| mm-vlongstop-move-across-identity | move-once test, another-identity row | `:200: once a read answered under another identity: the frontier is 2026-12-25 05:33:41.56 ... (set true), want 0001-01-01 00:00:00.000000001 +0000 UTC` (scratch, reversed) |
| mm-vlongstop-earliest-as-zero | move-once test, all four rows | `:131: with no owed read answered: the frontier is 0001-01-01 00:00:00 +0000 UTC (set false), want 0001-01-01 00:00:00.000000001 +0000 UTC` (and `:196`, `:211`, `:166`) (scratch, reversed) |
| mm-vlongstop-earliest-left-out | move-once test, all four rows | same lines as earliest-as-zero (scratch, reversed) |
| mm-vlongstop-set-at-find | survives test, five of six rows | `marks_frontier_survives_live_test.go:89: the markheld hold after the activation's: the frontier is 2026-12-25 05:36:55.49 ... (set true), want 0001-01-01 ...`; `:171`, `:256`, `:205: no frontier while the reconcile holds the listed session`, `:133: fanout-b's activation set no frontier during its hold` (scratch, reversed) |
| mm-vlongstop-sources-before-set | survives test, all six rows | `:89`, `:171`, `:256`, `:205`, `:133`, `:114: the write-back's pending view: the frontier is 2026-12-25 05:39:04.74 ... (set true), want 0001-01-01 ...` (scratch, reversed) |

mm-vlongstop-move-on-partial-end first passed the scripted row (exit=0): the row's oldest owed source stood still,
so a re-read gave the same time. The row now takes every source (stepThrough) while both holds stand, so a re-read at
the partial end gives a later time. The row passes on the shared tree after the change (7.79s).

mm-vlongstop-drop-field-for-room first passed TestARefusedCommitKeepsTheFrontier twice (exit=0). Under the control the
retry without the field was refused too ("maximum bytes exceeded"): a 200-byte checkpoint whose stored record is 520
bytes is refused with 546 bytes of room and lands with 580, so the server counts a batch's message about 27 to 60
bytes past the record it stores, and the test's fill of stored size + 26 left no room for either commit. The test now
finds that room first (`commitRoom`: from 24 bytes past the stored record in steps of 8, each commit landing), then
fills to it + 2, so the commit without the frontier fits and the one with it (field of 40+ bytes) does not.
PASS 12.51s after the change (32.60s once on a loaded pod with a search from 8).

All 20 controls I wrote are proven (above).

The six re-cut controls (context only; header and content as their owners wrote them), each run against its own test
in the scratch copy and reversed:

| Re-cut control | Test | Result |
| --- | --- | --- |
| commit-at-rebuild-start (INFRA-8633) | TestACommitDuringARebuildInPlaceKeepsTheRestoreOwed (store) | FAIL as meant: `restore_live_test.go:981: a commit step during the rebuild in place: store: partition 1's checkpoint goes back from 6 to 4` |
| commit-settles-restore (INFRA-8633) | same | FAIL as meant: `restore_live_test.go:983: after a commit step during the rebuild in place, partition 1's checkpoint is {... SourceSeq:7 ...}` |
| resume-above-checkpoint (INFRA-8633) | TestAForcedRestartRecopiesEveryEligibleSourceAboveTheCheckpoint (store) | FAIL as meant: `restore_live_test.go:1608: resume above checkpoint 5 at source 6: scan: partition 1 was handed source 6, at or below the last it has, 11` |
| lag-gauge-delivered-only (INFRA-8633) | TestTheOwnersOwedReadAnswersAndKeepsItsLastAnsweredRead | FAIL as meant: `owed_live_test.go:91: with a source above the committed checkpoint: LastOwedRead = {Outcome:2 Answered:2 ...}, true; want the source 4 ... owed, true` |
| mm-vmail-count-every-key (MmZero's) | TestTheStandingCountCountsStandingRecordsAlone | FAIL as meant: `marks_stats_live_test.go:81: from the owner's start: MarkStats names the standing marks [{Session:ends-identity ...} ...]` |
| mm-vmail-off-behind-hold (MmZero's) | TestRefusedOffComesAheadOfEveryHold | FAIL as meant with the current shared text (~06:03Z): `marks_step_live_test.go:255: testwait: …/an_undeclared_owner_under_the_gate: gave up waiting for fan-out's answer to the mark … of ses_off_0` (the later rows then ran out of the binary's deadline). My two earlier passing runs applied an older text: `prove.sh` applied the scratch copy's `controls/` file, synced ~04:50Z, before MmZero's ~05:05Z re-cut. Of the 29 patches I proved, it was the only one whose scratch copy differed from the shared file (cmp). |

## INFRA-8633's tests my lines reach (Main's ask), run by name one at a time on the shared tree (~05:50Z)

Chosen by grep of scan/router/service tests for commit counts (`MaxCommitsPerSecond`, held writes), owed-read seams
(`BeforeStoredTime`, `BeforeOwedInfo`, `LastOwedRead`, `ReadOwedNow`, read counters) and marks configuration in
INFRA-8633's own tests. Command: `go test -p 2 -tags natslive -parallel 1 -count=1 -run '^<Name>$' <pkg>`.

| Package | Test | Result |
| --- | --- | --- |
| scan | TestTheOwnersOwedReadAnswersAndKeepsItsLastAnsweredRead | PASS 5.85s |
| scan | TestTheOwnerReadsItsOwedSourceAtItsAcquisitionAndEachInterval | PASS 7.76s |
| scan | TestADrainingPartitionCommitsAtOnceWhenBatchSourcesSitAboveItsCheckpoint | PASS 11.27s |
| scan | TestACheckpointKeepsTheFieldsThisReleaseDoesNotKnowThroughItsOwnersCommits | PASS 3.99s |
| scan | TestPastTheSkewBoundTheScanReplicaStoresNothingUntilAReadingIsBackWithinIt | PASS 12.91s |
| router | TestADrainingOwnerCommitsAtOnceWhenBatchSourcesSitAboveItsCheckpoint | PASS 8.56s |
| router | TestACheckpointKeepsTheFieldsThisReleaseDoesNotKnowThroughItsOwnersCommits | PASS 4.18s |
| router | TestPastTheSkewBoundTheRouterReplicaStoresNothingUntilAReadingIsBackWithinIt | PASS 11.51s |
| router | TestARoutedOwnerAppliesAMark | PASS 11.33s |
| router | TestEveryArmReadsAMarkSourcesBlock | PASS 15.70s |
| service | TestHoldCausesAreReDerivedAtActivation (3 rows) | PASS 32.10s total (9.93 / 12.69 / 9.48s) |

Nothing broke; no fix was needed.

Not mine (the block assigns them to mm-service): mm-vlongstop-skip-held-at-start and mm-vlongstop-skip-held-later
(TestTheEndsFrontierTakesTheLowestHeldSource), mm-vlongstop-no-markpending-hold
(TestAMarkWritePendingPastTheBoundHoldsEnds), mm-vlongstop-label-form (TestTheServiceServesEveryMarkSeries), and
the held-source row of TestAFailedOwedReadTakesTheLastAnsweredRead; mm-vlongstop-ends-lag-ignored is the rule
tests' (mm-alerts).

## Departures

- The plan places mark and end decisions on the partition's goroutine; in this tree they run on job goroutines
  and reach the partition through the views hand-off, so a hold they begin is seen at the next drain, which reads
  the owed time at once (`ReadOwedNow`). `commitProgress`'s own observe (no I/O) covers the hold that appears with
  no drain: the batch bound's own commit (a mark's own put in flight whose P the commit passes).
- "Each fact copied from MarksGate's own state at each drain": the reconcile's gate (`restore.gated`) and the last
  mark-state answer of `MarksOn` (`noteMarkState`, the failed marks-on read's hold and every other Held of
  `markState`) are copied at each drain. `MarksOn` is called by mark jobs and by the ends step each second while
  the setting is on; with the setting off nothing reads the mark state, so a failed marks-on read holds nothing
  then (the gate still does).
- `MarkStats.Partitions` (not `PartitionsConfigured`) so the struct's alignment block, MmZero's lines, is unchanged.

## Where to resume (~06:05Z)

Done since the last stop: the -race run (PASS 21.07s, 0 `DATA RACE`); every untimed test re-run and timed; all 20
of my controls proven (two needed a test change: the predicate's scripted row and the refused-commit room); all six
re-cuts fail their tests as meant (off-behind-hold once run with its current text); INFRA-8633's 11 tests that count
commits or owed reads, or configure marks, pass by name (no fix needed); TestFailStoredTimeReadsFailsOnlyThatReplicasReads
seen red through a scratch fault; every one of the 873 patches under `controls/` passes `git apply --check` on the
shared tree (~05:47Z).

Checks at the end: `gofmt -l` on every file I wrote or added lines to: clean (rc=0). `go test -run
'^TestEndsFrontierTable$' ./internal/fanout/marks/`: ok. `go vet -p 2 -tags natslive ./internal/fanout/...
./listenerwire/` on the shared tree: FAILS on another worker's half-written line,
`internal/fanout/scan/marks_loop.go:557:5: l.publishStanding undefined` (in `setView`, after my `noteView` line; not
mine; still there at ~06:04Z). The same vet in the scratch copy (`GOWORK=off`), with my current files copied in:
clean (vet-rc=0).

Open:
1. Once `publishStanding` lands, re-run `go vet -tags natslive ./internal/fanout/...` on the shared tree.
2. Main adds the `scan_frontier_race_test` target and runs Gazelle (Main's message, ~05:20Z). Bazel not run by me.
3. Rows that need mm-service (above): not written by me.
