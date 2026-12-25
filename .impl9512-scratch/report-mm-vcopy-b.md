# Report: block mm-vcopy, worker VCopyB (INFRA-9512)

Share: `marks-v-copy` (15), CR1 to CR36, `TestMarksVCopy15CR01` … `TestMarksVCopy15CR36` in
`packages/envoy/internal/fanout/markcheck/marks_vcopy15a_live_test.go`, and the shared helpers
`packages/envoy/internal/fanout/markcheck/copyrules.go`.

Bar: copy rules v7 (each case's Run and Pass), Verification v17 (15).

## Setup

- Worktree for remote runs: `/legion/scratch/tmp/vcopyb.7pwH/tree`, from snapshot
  e4c1642c9f00b239a822a2a14c981b384ad4a741 (`origin/scratch/INFRA-9512-implementer`).
- Scratch ref: `refs/heads/scratch/INFRA-9512-vcopyb`.
- Remote form: `"$LEGION_REMOTE_TEST" --ref <sha> --class build-nosandbox-spot --mem 8Gi --sh 'packages/envoy/internal/fanout/markcheck/remote-case.sh Copy15CRnn [scaled]'`.

## Files

- `packages/envoy/internal/fanout/markcheck/copyrules.go` (natslive, non-test): the copy rules'
  cases' shared helpers, which VCopyC uses: `CopyHooks`, `HookedFanoutOptions`, `Fanout.Crash`,
  `TakeOver`, `AtScale`, `FanoutAt`/`MarksAt`, `MarkCopyOf`, `RecordAt`, `Reconciled`, `Generation`,
  `MarkHeldOf`, `HeldStands`, `PutMarkCopy`/`PutMarkRecord`/`PutFanoutValue`/`PutMarksValue`,
  `DeleteMessage`, `RestoreFanout`, `RestoreWakesOf`, `AwaitCopy`/`AwaitRecordOf`/`AwaitReconciled`,
  `Fanout.Series` (`SeriesSample`; renamed from `Sample`, which VCopyA's `judgerule.go` takes),
  `ReconcileHeld`, `HeldSessions`, `RegisteredContext`, `MarkAnswered`/`MarkApplied`, `SameMark`,
  `CopiesRecord`, `AwaitCheckpointPast`, `FillMarks`/`FreeMarks`, `SessionGate`, `Signals`.
- `packages/envoy/internal/fanout/markcheck/marks_vcopy15a_live_test.go` (natslive): the cases;
  unexported helpers take the prefix `cra` (VCopyA uses `vcopy`, VCopyC `crc`).

## Cases

| CR | Test | Written | Scaled run | Record run |
| --- | --- | --- | --- | --- |
| CR1-CR5, CR15 | `TestMarksVCopy15CR01`…`05`, `15` | yes, vet clean | running at 1799caff | - |
| CR6-CR14 | `TestMarksVCopy15CR06`…`14` | yes, vet clean | - | - |

## Controls

| Control | Lowest test (pod) | Failing line | Case record run (remote) |
| --- | --- | --- | --- |

## Departures

- CR2 (iii) is the store's own test (`TestWriteOwnKeyIsFencedByTheOwnerKey`), as the case says
  ("In the store's tests"); the rig case runs (i) and (ii).
- Cases that wait for fan-out's own delete of an ended (a) record (CR6, CR10, CR13) wait
  `EndKeyKeep` at `marks-v-mail`'s setting (15 minutes in a record run, a quarter scaled), as
  Verification (15) shortens only the tombstone keep, the identity purge hour, the restored-record
  window and the held-reconcile hour.

## Where to resume

Pushed 1799caff (CR1-5, CR15) on `scratch/INFRA-9512-vcopyb`; scaled runs in flight. CR6-CR14
written in the shared tree, not yet pushed.
