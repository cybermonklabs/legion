# Report: block mm-vcopy, worker VCopyB (INFRA-9512)

Share: `marks-v-copy` (15), CR1 to CR36, `TestMarksVCopy15CR01` … `TestMarksVCopy15CR36` in
`packages/envoy/internal/fanout/markcheck/marks_vcopy15a_live_test.go`, and the shared helpers
`packages/envoy/internal/fanout/markcheck/copyrules.go`. Bar: copy rules v7 (each case's Run and
Pass), Verification v17 (15).

Status: **unfinished** (stopped at the request budget, 2026-12-25 ~12:45Z). No case has a recorded
PASS yet; no control has been run in this block.

## Setup

- Worktree for remote runs: `/legion/scratch/tmp/vcopyb.7pwH/tree` (detached, from snapshot
  e4c1642c), with my commits on top. Second worktree for control `git apply --check`:
  `/legion/scratch/tmp/vcopyb.7pwH/ctl` (e4c1642c, untouched). Remote logs: `/legion/scratch/tmp/vcopyb.7pwH/logs/`.
- Scratch ref: `refs/heads/scratch/INFRA-9512-vcopyb`, now at
  622ace58112f4b09ecc5388593239eda22a665c5 (CR1-CR15, copyrules.go, the shared tree's
  `remote-case.sh` and VCopyA's `judgerule.go`, on e4c1642c). Earlier push 1799caff (CR1-5, CR15).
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
- `packages/envoy/internal/fanout/markcheck/marks_vcopy15a_live_test.go` (natslive): cases CR1-CR21
  written; helpers prefixed `cra` (VCopyA uses `vcopy`, VCopyC `crc`).

Vet state: `go vet -tags natslive ./internal/fanout/markcheck/` clean in the worktree for
copyrules.go up to `MarkTitled`/`RaiseMarksLimit` and the test file through CR15 (at 622ace58).
**Not vetted yet**: in copyrules.go `DeleteKey`, `WatchAnswers`/`TimedAnswers`, `ErrCode` (and
the `encoding/json` import); in the test file CR16-CR21, `craGateOn`, and the CR8 switch from the
removed `craErrCode` to `ErrCode`. Both files are gofmt clean.

## Cases

| CR | Test | State |
| --- | --- | --- |
| CR1-CR5, CR15 | `TestMarksVCopy15CR01`…`05`, `15` | written, vet clean; first scaled runs at 1799caff died on remote-case.sh's old pattern (`usage`, exit 2; the snapshot's script refused `Copy15CR01`); rerun in flight at 622ace58 |
| CR6-CR14 | `…CR06`…`14` | written, vet clean; scaled runs in flight at 622ace58 |
| CR16-CR21 | `…CR16`…`21` | written in the shared tree, not vetted, not pushed |
| CR22-CR36 | — | not written (designs below) |

Remote runs in flight at the stop (they die with this session; start them again):
- `"$LEGION_REMOTE_TEST" --ref 622ace58112f4b09ecc5388593239eda22a665c5 --class build-nosandbox-spot --mem 8Gi --out logs/s2-a.log --sh 'm=packages/envoy/internal/fanout/markcheck/remote-case.sh; for c in 01 02 03 04 05 07 08 09 11 12 14 15; do $m Copy15CR$c scaled; done'`
- the same with `--out logs/s2-b.log` and `for c in 06 10 13` (the cases that wait EndKeyKeep).

## Controls

None run yet. All of CR1-CR36's controls exist under `controls/` (`mm-vcopy-cr01-*` … `cr36-*`,
and `mm-vcopy-copy-forward-at-restart` for CR5). Plan, given the saturated pod: prove each against
its lowest test on the remote route in a chained `--sh` job at my pushed head, applying the patch in
the job (`git apply packages/envoy/internal/fanout/controls/<name>.patch && (cd packages/envoy && go
test -tags natslive -p 1 -parallel 1 -count=1 -v -run '^<Test>$' ./<pkg>/); git apply -R …`), then
its case's record run the same way through `remote-case.sh Copy15CRnn`. This differs from the plan's
pushed control commit (`legion/INFRA-9512.control-<patch>`): the job applies the one patch to the
pushed head instead. Caller to confirm or overrule.

## Departures (so far)

- CR2 (iii) is the store's own test (`TestWriteOwnKeyIsFencedByTheOwnerKey`), as the case says.
- CR3 runs the tie under a restore of envoy_fanout (its Run names a restored owner key), so
  marks-reconciled's write is observable.
- CR6, CR10, CR13 wait fan-out's own delete of an (a)-ended record at `marks-v-mail`'s EndKeyKeep
  (15 min record, a quarter scaled); Verification (15) shortens only the tombstone keep, identity
  purge, restored window and held-reconcile hour. Their scaled runs exceed the brief's 25 s aim.
- Planted stand-ins where the state only aged-out or deleted keys produce: CR16's deleted record and
  CR19 (both sessions) planted; CR20's A record and CR21's E record deleted by the operator in
  place of fan-out's delete at its keep; CR13/CR14 model forced recoveries as restores from a
  snapshot of the stream before the lost writes.
- CR9 holds the create's replay (`BeforeMarkDecision`) so the written-back pending stands, and its
  restart is a crash-restart.
- CR16 sets the re-wake interval to at least 3 minutes in both scales, as its Run states.

## Where to resume

1. Vet once in the worktree after copying the two files in (`cp` from the shared tree to
   `/legion/scratch/tmp/vcopyb.7pwH/tree/packages/envoy/internal/fanout/markcheck/`), rebased on the
   new snapshot bede3ae0 (Main asked new remote commits to base on it); fix CR16-CR21 compile errors.
2. Read the results of the two jobs above (or rerun them); fix failing cases.
3. Write CR22-CR36. Designs, from the lower tests read: CR22 (2 partitions; planted held.<sid>
   restored by a repair, and envoy_fanout recreated empty; settle deletes held; mark.* listing
   before held.* via `WatchAnswers` on STREAM.INFO), CR23 (deposed owner paused at
   `BeforeCreateHeld`/`BeforeCreateMarkheld` under an unreadable copy after an envoy_fanout restore,
   `TakeOver` to B; minute sweep ≤ ~75 s; refused markheld create), CR24 (hold by undecodable record
   + mark, settle by putting the record back; MSG.DELETE after MSG.GET in `TakeSubjects`, no marker,
   re-create header `Nats-Expected-Last-Subject-Sequence: 0`), CR25-CR28
   (`TestTheGenerationIsWrittenInItsOrder` rows), CR29/CR30 (`UnreadableKeys.Key(marks-identity)`,
   series `reconcile_put`/`marks-identity`, `craJudgeHeld`, purge at Settings.IdentityPurge), CR31
   (takeover + partition-0 restart in a reconcile, damage hold), CR32 (`TestTheReconcileWaitsForItsFence`
   port, stale answers below F), CR33 (`RewriteAnswers` putting the leader in `cluster.replicas`),
   CR34 (2 partitions, a page below own last write), CR35 (restore envoy_context_records, mark with
   no context → not_owner at once), CR36 (`TestTheCheckpointStaysBelowAPendingMark` CR36 row port,
   batch bound 16).
4. Push one batch; chained scaled then record runs (two jobs at a time); then the controls as above.
5. Keep this report current.
