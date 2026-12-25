# Report: block mm-vcopy, worker VCopyB (INFRA-9512)

Share: `marks-v-copy` (15), CR1 to CR36, `TestMarksVCopy15CR01` … `TestMarksVCopy15CR36` in
`packages/envoy/internal/fanout/markcheck/marks_vcopy15a_live_test.go`, and the shared helpers
`packages/envoy/internal/fanout/markcheck/copyrules.go`. Bar: copy rules v7 (each case's Run and
Pass), Verification v17 (15).

Status: **in progress** (resumed ~14:10Z on Main's instruction, after the pinned-client bound). Head
ab2149d6; record PASS for CR1-CR5, CR7 so far; no control run yet. See "Where to resume".

## Setup

- Worktree for remote runs: `/legion/scratch/tmp/vcopyb.7pwH/tree` (detached, from snapshot
  e4c1642c), with my commits on top. Second worktree for control `git apply --check`:
  `/legion/scratch/tmp/vcopyb.7pwH/ctl` (e4c1642c, untouched). Remote logs: `/legion/scratch/tmp/vcopyb.7pwH/logs/`.
- Scratch ref: `refs/heads/scratch/INFRA-9512-vcopyb`, now at
  ab2149d65de24701d717cc6d67efc61ccbae1fbb (CR1-CR36, copyrules.go, the two new controls,
  `vcopyb-controls.sh` and the pinned-client bound, on snapshot
  31bcd028e4bdec7a3e73d8e57e085cdb6382bac8). Earlier: b4d94c34, 8d8ae472, c26cf623, 622ace58.
- Main's rules since 11:20Z: at most two remote runs in flight per worker, cases chained in one
  `--sh` job; `go vet` of markcheck once per push, one tag set; podgo.sh has two slots. A remote job
  waited ~35 minutes in the queue before it ran (11:03Z launch, 11:38Z start).

## Files

- `packages/envoy/internal/fanout/markcheck/copyrules.go` (natslive, non-test; VCopyC uses it):
  `CopyHooks`, `HookedFanoutOptions`, `Fanout.Crash` (proxy cut, holds released into the cut,
  bounded drain, no commit), `TakeOver` (liveness withheld), `AtScale`, `FanoutAt`/`MarksAt`,
  `MarkCopyOf`, `RecordAt`, `Reconciled`, `Generation`, `MarkHeldOf`, `HeldStands`,
  `PutMarkCopy`/`PutMarkRecord`/`PutFanoutValue`/`PutMarksValue`, `DeleteMessage`, `DeleteKey`,
  `RestoreFanout`, `RestoreWakesOf`, `AwaitCopy`/`AwaitRecordOf`/`AwaitReconciled`,
  `Fanout.Series` (`SeriesSample`; renamed from `Sample`, which VCopyA's `judgerule.go` owns),
  `ReconcileHeld`, `HeldSessions`, `RegisteredContext`, `MarkAnswered`/`MarkApplied`, `MarkTitled`,
  `SameMark`, `CopiesRecord`, `AwaitCheckpointPast`, `FillMarks`/`FreeMarks`, `RaiseMarksLimit`,
  `SessionGate`, `Signals`, `UnreadableKeys` (MarkStore wrap: listed-but-unreadable keys and
  records), `FenceHold` (MarkStore wrap holding fanout-fence puts), `SeriesScraper`
  (`markcheck.Sample` for `JudgeRule`), `WatchAnswers`/`TimedAnswers`, `ErrCode`.
- `packages/envoy/internal/fanout/markcheck/marks_vcopy15a_live_test.go` (natslive): cases CR1-CR36
  written; helpers prefixed `cra` (VCopyA uses `vcopy`, VCopyC `crc`).
- `packages/envoy/internal/fanout/controls/mm-vcopy-cr21-settle-first-change.patch`,
  `controls/mm-vcopy-cr31-damage-no-gate.patch`: new controls (see Controls).
- `packages/envoy/internal/fanout/fanouttest/fanouttest.go` (Main's instruction, 14:05Z; the
  matching local change INFRA-8633's implementer agreed to until its deadline commit bounds the
  rig's pinned client): `Users.KeepPinnedLogging` bounds the pinned client's request and
  bucket-read waits as production's defaults do. Exact text, line 557-558 (doc comment 552-554):

  ```go
  // its first client is dialled, logging each dial that failed to log. Its requests and bucket reads
  // each wait bus.RequestTimeout at most, as a deployment's do, so a request whose answer is lost
  // fails at that bound, not at the test's give-up. It closes when the test ends.
  ...
  	options := append(bustest.AnsweredOnTheWallClock(t), bus.WithRequestWait(bus.RequestTimeout), bus.WithBucketReadTimeout(bus.RequestTimeout))
  	pinned := store.KeepPinnedClient(context.Background(), t.Name(), urls, u.Fanout.Seed, log, options...)
  ```

  It replaces `store.KeepPinnedClient(…, log, bustest.AnsweredOnTheWallClock(t)...)`. Which option
  `bus.Bounded` reads: `leaderStoredMessage` bounds its ctx by `requestBound`, which (no
  `WithRequestTimeout`, a ctx with no deadline) takes `jetStreamWait()` = `cmp.Or(requestWait,
  RequestTimeout)`; `AnsweredOnTheWallClock` set `WithRequestWait` and `WithBucketReadTimeout` to the
  time left until the give-up, so the later options, applied after them, set both back to
  `bus.RequestTimeout` (10 s), production's default for each (`jetStreamWait`,
  `ownBucketReadTimeout`). `WithStartHangGuard` stays the bustest value.

Vet: `podgo.sh go -C packages/envoy vet -tags natslive ./internal/fanout/fanouttest/
./internal/fanout/markcheck/` in the worktree (all three files copied in, on 31bcd028): clean, no
output (14:08Z, 51s). Earlier vets of markcheck alone: clean. All files gofmt clean.

## Cases

Pushes of `refs/heads/scratch/INFRA-9512-vcopyb`: 622ace58 (CR1-CR15 on e4c1642c); c26cf623
(CR1-CR21 on 31bcd028); 8d8ae472259b35b99727c2ef85de4bda950a070a (CR1-CR36, the CR9/CR30/CR31
fixes, the two new controls and `vcopyb-controls.sh`, on 31bcd028).

Each remote run is one chained `--sh` job:
`"$LEGION_REMOTE_TEST" --ref <sha> --class build-nosandbox-spot --mem 8Gi --out logs/<log> --sh
'm=packages/envoy/internal/fanout/markcheck/remote-case.sh; for c in <nn>...; do $m Copy15CR$c [scaled]; done'`.
Logs under `/legion/scratch/tmp/vcopyb.7pwH/logs/`: `s2-a.log`, `s2-b.log` (scaled, 622ace58);
`s3-scaled.log` (scaled CR08 16 17 18 21 10 14 19 20, c26cf623); `r3-record.log` (record CR01-05 07
09 …, c26cf623; stopped by me at CR09, see below); `s4-scaled.log` (scaled CR22 24 25 26 27 28 30 31
32 33 34 35 36 09 23 29, 8d8ae472).

| CR | Scaled | Record | Note |
| --- | --- | --- | --- |
| CR1 | `--- PASS: TestMarksVCopy15CR01 (14.44s)` (622ace58) | `--- PASS: TestMarksVCopy15CR01 (14.57s)` (c26cf623) | |
| CR2 | `--- PASS: TestMarksVCopy15CR02 (14.50s)` (622ace58) | `--- PASS: TestMarksVCopy15CR02 (14.50s)` (c26cf623) | |
| CR3 | `--- PASS: TestMarksVCopy15CR03 (9.81s)` (622ace58) | `--- PASS: TestMarksVCopy15CR03 (19.13s)` (c26cf623) | |
| CR4 | `--- PASS: TestMarksVCopy15CR04 (16.40s)` (622ace58) | `--- PASS: TestMarksVCopy15CR04 (17.01s)` (c26cf623) | |
| CR5 | `--- PASS: TestMarksVCopy15CR05 (14.93s)` (622ace58) | `--- PASS: TestMarksVCopy15CR05 (18.09s)` (c26cf623) | |
| CR6 | `--- PASS: TestMarksVCopy15CR06 (271.30s)` (622ace58) | not yet | waits EndKeyKeep |
| CR7 | `--- PASS: TestMarksVCopy15CR07 (20.47s)` (622ace58) | `--- PASS: TestMarksVCopy15CR07 (21.64s)` (c26cf623) | |
| CR8 | `--- PASS: TestMarksVCopy15CR08 (6.48s)` (c26cf623) | not yet | 622ace58 failed (1771.30s): the case waited for the first mark's answer, which by design only the owner's retry gets; fixed |
| CR9 | `--- PASS: TestMarksVCopy15CR09 (27.27s)` (622ace58, old design) | stuck at c26cf623 (stopped) | record at c26cf623: the case waited for the replacement before the restart; a running fan-out replaces a tombstone holding pending only once it loads it, at a start. Changed at 8d8ae472 as CR9's Run says (wait out the keep, then restart). Scaled at ab2149d6 then stuck before the restart: the scaled keep (7.5 s) ended before the write-back (~10 s in), so the copy was written back as pending alone and the wait for the tombstone holding pending never held. Fixed (both trees, not yet run): the keep is the stated 30 s in both scales |
| CR10 | `--- FAIL: TestMarksVCopy15CR10 (267.63s)` (622ace58) | not yet | the planted prior's keep had passed before the restore; fixed at c26cf623 (TombstoneKeep 2×EndKeyKeep); rerun in `s3-scaled.log` |
| CR11 | `--- PASS: TestMarksVCopy15CR11 (17.62s)` (622ace58) | not yet | |
| CR12 | `--- PASS: TestMarksVCopy15CR12 (10.85s)` (622ace58) | not yet | |
| CR13 | `--- PASS: TestMarksVCopy15CR13 (264.40s)` (622ace58) | not yet | waits EndKeyKeep |
| CR14 | `--- PASS: TestMarksVCopy15CR14 (11.51s)` (622ace58) | not yet | rerun at c26cf623 (fan-out's own delete) |
| CR15 | `--- PASS: TestMarksVCopy15CR15 (18.41s)` (622ace58) | not yet | |
| CR16 | `--- PASS: TestMarksVCopy15CR16 (324.93s)` (ab2149d6, `s5-a.log`) | not yet | c26cf623 failed (1771.03s): `marks_vcopy15a_live_test.go:1185: … gave up waiting for a copy while the forward write is refused: ses_cr16_other's mailbox … to hold [registration copy 548] …; last read: []`; the case required the registration marker beside the copy, and both had gone at their CopyTTL (2m45s scaled) while the case waited fan-out's delete at EndKeyKeep. Fixed: wait for the copy's item alone |
| CR17 | `--- PASS: TestMarksVCopy15CR17 (11.52s)` (c26cf623) | not yet | |
| CR18 | `--- PASS: TestMarksVCopy15CR18 (7.45s)` (c26cf623) | not yet | |
| CR19, CR20 | not run (s3 died with my turn at CR10) | not yet | rerun in `s5-a.log` (ab2149d6) |
| CR21 | `--- PASS: TestMarksVCopy15CR21 (277.82s)` (ab2149d6, `s5-a.log`) | not yet | c26cf623 failed (1770.78s): `marks_vcopy15a_live_test.go:1483: … gave up waiting for marks-reconciled to name envoy_session_marks' 55e5c7fb… and envoy_fanout's 0c99a0fd…; last read: {MarksStreamID: FanoutStreamID:0c99a0fd… Generation:2}`; stacks showed two fan-out leader reads of `KV_envoy_session_marks` (ends-identity from `endsIdentityNamed`; a held session's record from `settleHeld` → `readSession`) blocked 25 minutes in `leaderStoredMessage` → `bus.Bounded`, both sent as the restore deleted the stream: the known rig issue (Main), fixed by the pinned-client bound (Files) |
| CR22 | `--- PASS: TestMarksVCopy15CR22 (23.21s)` (8d8ae472) | not yet | |
| CR24 | `--- PASS: TestMarksVCopy15CR24 (65.47s)` (8d8ae472) | not yet | |
| CR25 | `--- PASS: TestMarksVCopy15CR25 (285.98s)` (ab2149d6, `s5-a.log`) | not yet | 8d8ae472 failed (1770.94s): `marks_vcopy15a_live_test.go:1837: … gave up waiting for the held series to name the unreadable wake-key …`; the wrapper never reached partition 0's own wake-key read. Fixed: plant an undecodable wake-key, as the lower row does |
| CR26 | `--- PASS: TestMarksVCopy15CR26 (7.40s)` (8d8ae472) | not yet | |
| CR27 | `--- PASS: TestMarksVCopy15CR27 (17.40s)` (8d8ae472) | not yet | |
| CR28 | `--- PASS: TestMarksVCopy15CR28 (18.53s)` (8d8ae472) | not yet | |
| CR35 | `--- PASS: TestMarksVCopy15CR35 (5.70s)` (ab2149d6, `s5-a.log`) | not yet | marks the no-context session before the restore too, so fan-out holds a no-head revision to drop (as `TestANoHeadListingDropsItsFenceAtANewIdentity` does), and bounds the post-restore answer at 10 s |
| CR30 | `--- FAIL: TestMarksVCopy15CR30 (1770.32s)` (ab2149d6, old code) | not yet | `marks_vcopy15a_live_test.go:2119: … gave up waiting for fanout-a's marks gate to answer On …`: that code wrapped marks-identity's reads in the marks store, which partition 0's purge read goes around (`scan.(*marksLoop).readKey` reads the leader directly), so no purge came. Fixed (both trees, not yet run): plant an undecodable marks-identity, as `TestAnUnreadableIdentityHoldsTheReconcilePastThePurge` does; `UnreadableKeys.KeyAt` removed as unused |
| CR31-CR34, CR36, CR09, CR23, CR29 | queued at ab2149d6 (`s5-a.log`: CR09 10 14 19 20; `s5-b.log`: CR31 32 33 34 36 23 29) | not yet | |

## Controls

Main's decision (12:50Z): each control runs on the remote route by applying its patch inside the job
at my pushed head; the job's log shows, per control, the `git apply` of the named patch, `git diff
--stat` after it, the lowest tests' and the case's own `--- FAIL:` lines, then the reversal. This
departs from the plan's pushed control commit per patch (the pod's launch limit).

Runner: `vcopyb-controls.sh <nn>...` at the scratch commit's root (scratch only, not in the shared
tree): for each control of CRnn, `git apply`, `git diff --stat`, `go test -tags natslive -p 1
-parallel 1 -count=1 -v -timeout 20m -run '^(<lowest tests>)$' <their packages>`, then the case's
record run `go test -tags natslive -p 1 -parallel 1 -count=1 -v -timeout <bound> -run
'^TestMarksVCopy15CRnn$' ./internal/fanout/markcheck` (remote-case.sh's record command with a bound
per case: 15m, 30m for CR16/CR29, 35m for CR6/CR10/CR13, so a control that holds a wait ends at
the bound with the case's own give-up line), `git apply -R`, `git diff --stat`. All 57 controls of
CR1-CR36 pass `git apply --check` at the worktree head.

New controls written (the rows name them, `controls/` lacked them):
- `controls/mm-vcopy-cr21-settle-first-change.patch`: `marks.UnionHeldChange` keeps the first
  stored change alone (its identities and its stores) -> `TestTheHeldChangeIsTheUnionOfBothChanges`,
  then `TestAnUnreadableSessionKeyHoldsOnlyItsSession`, then `TestMarksVCopy15CR21`.
- `controls/mm-vcopy-cr31-damage-no-gate.patch`: `store.Owner.RecordGate` records nothing while the
  owner key's phase is damaged -> `TestPartitionZeroCountsOnlyCurrentGates`, then
  `TestMarksVCopy15CR31`.

`mm-vcopy-cr35-fence-across-restore`'s header names `TestANoHeadListingDropsItsFenceAtANewIdentity`;
the plan names `TestANoHeadRefusalNeedsTheLeadersListing`; the runner runs both.

## Departures (so far)

- CR2 (iii) is the store's own test (`TestWriteOwnKeyIsFencedByTheOwnerKey`), as the case says.
- CR3 runs the tie under a restore of envoy_fanout (its Run names a restored owner key), so
  marks-reconciled's write is observable.
- CR6, CR10, CR13 wait fan-out's own delete of an (a)-ended record at `marks-v-mail`'s EndKeyKeep
  (15 min record, a quarter scaled); Verification (15) shortens only the tombstone keep, identity
  purge, restored window and held-reconcile hour. Their scaled runs exceed the brief's 25 s aim.
- Fan-out's own removals (Main's ruling, 12:50Z): where the words have fan-out delete a record, a
  key or a tombstone at its keep, the case ends the mark by its owner's end (a) and waits fan-out's
  delete at EndKeyKeep (`craOwnerEnded`, `craDeleted`): CR10, CR14, CR16, CR19, CR20, CR21, CR29,
  CR33; tombstones go at fan-out's shortened TombstoneKeep (`craTombstoneKeep`, 30 s, scaled). Planted
  states stay only where the Run names a state: CR18's missing identity records, CR19's copy that
  holds only pending, CR25-CR28's generation states, CR31's damage (an operator's planted damage).
- CR13/CR14 model a forced recovery as a restore of the stream from a snapshot taken before the
  lost writes.
- CR9 holds the create's replay (`BeforeMarkDecision`) so the written-back pending stands, and its
  restart is a crash-restart.
- CR16 sets the re-wake interval to at least 3 minutes in both scales, as its Run states.
- CR36 uses the lower test's batch of 4 with the authority pass an hour apart, not 16.
- CR25's variant plants an undecodable wake-key (as `TestTheGenerationIsWrittenInItsOrder`'s row
  does) rather than wrapping its reads: a wrapped read never held the reconcile at wake-key.

## Where to resume

Stopped 2026-12-25 ~14:00Z at the request budget. Head of `refs/heads/scratch/INFRA-9512-vcopyb`:
b4d94c34a4479a9af3e6144a83b5c2946f88a737 (CR1-CR36, the CR9/CR16/CR25/CR30/CR31/CR35 fixes, the two
new controls and `vcopyb-controls.sh`, on snapshot 31bcd028; vet clean in the worktree, 13m11s). The
shared tree's two files are the same as the head's. Per Main (13:3xZ), keep basing remote commits on
31bcd028 and do not vet the shared tree's fan-out packages until Main sends a snapshot that compiles
with INFRA-9901 (MmRecords9901 may adapt `craPutHeld`'s `native.Held` to the empty marker).

**In flight when the session ends (they die with it):** `logs/s3-scaled.log` (c26cf623: CR10, CR14,
CR19, CR20 left) and `logs/s4-scaled.log` (8d8ae472: CR30 31 32 33 34 35 36 09 23 29 left). Read
what each log holds, then run what is left again at b4d94c34.

1. CR21 (open): find the ctx of the two hung leader reads (`scan.(*marksLoop).runReconcile` →
   `settleHeld`, `runEnds` → `endsIdentityNamed`) and why `requestBound` never ended them; decide
   fan-out defect (report to Main) or rig artefact (fix the case). Rerun CR21 alone, scaled.
2. Scaled runs at b4d94c34 of CR16, CR25, CR35 and every case not yet passing scaled (CR10, CR14,
   CR19, CR20, CR23, CR29-CR34, CR36, CR09 at the head), one chained `--sh` job each batch:
   `"$LEGION_REMOTE_TEST" --ref b4d94c34a4479a9af3e6144a83b5c2946f88a737 --class build-nosandbox-spot --mem 8Gi --out logs/<log> --sh 'm=packages/envoy/internal/fanout/markcheck/remote-case.sh; for c in <nn>...; do $m Copy15CR$c scaled; done'`
   (`cwd` `/legion/scratch/tmp/vcopyb.7pwH`; at most two jobs in flight).
3. Record runs (same command without `scaled`) of every case whose scaled run passes. Record PASS so
   far: CR1-CR5, CR7 (c26cf623). Passing scaled and waiting for a record run: CR6, CR8, CR11, CR12,
   CR13, CR15, CR17, CR18, CR22, CR24, CR26, CR27, CR28 (CR6, CR13 take over 15 minutes record).
4. Controls: `--sh 'bash vcopyb-controls.sh 01 02 03 04 05 07'` at the head first (their cases pass
   record), then the rest as their record runs pass; record each control's `git apply`, diffstat,
   lowest tests' `--- FAIL` lines, the case's own `--- FAIL: TestMarksVCopy15CRnn` line and the
   reversal here.
5. Delete my scratch dir `/legion/scratch/tmp/vcopyb-ctl.IfwO` (patch generation copies) when done.
