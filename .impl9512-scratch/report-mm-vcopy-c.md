# Report: block mm-vcopy, worker VCopyC (INFRA-9512): case (15), CR37 to CR73

Status: in progress (started 2026-12-25 ~10:30Z).
Workspace: `/legion/workspaces/cybermonklabs/legion/infra-9512`. File: `packages/envoy/internal/fanout/markcheck/marks_vcopy15b_live_test.go`
(`TestMarksVCopy15CR37` ... `TestMarksVCopy15CR73`). No commit or jj/git write in the shared tree. No Bazel.
Remote worktree: `/legion/scratch/tmp/vcopyc.FNHY/tree` (detached, from e4c1642c), scratch ref `refs/heads/scratch/INFRA-9512-vcopyc`.
Each scratch commit = e4c1642c + markcheck's `copyrules.go` (VCopyB), `judgerule.go` (VCopyA), `marks_vstorage_live_test.go`
(its `registered`, `markApplied`, `awaitRecord`, `endedBy`, `restoreMarks`, `awaitRestoreWake` helpers), `remote-case.sh`
(MmVmailC's pattern fix `^[A-Z][A-Za-z0-9]*$`, now in the shared tree) and my file. Other workers' test files are not in it.

## Decisions and coordination
- Helpers: VCopyB's `copyrules.go` (HookedFanoutOptions, Crash, TakeOver, AtScale, MarkCopyOf, RecordAt, Reconciled,
  Generation, PutMarkCopy/PutFanoutValue/..., DeleteMessage, RestoreFanout, Fanout.Series/ReconcileHeld); VCopyA's
  `JudgeRule`. Mine are `crc`-prefixed in my file. VCopyA/VCopyB `Sample` clash reported; settled (VCopyB's is SeriesSample).
- remote-case.sh rejected `Copy15CRnn`; MmVmailC widened it to `^[A-Z][A-Za-z0-9]*$`.
- Pod: vet once per push (Main); at most two remote runs in flight, cases chained in one `--sh` job (Main).

## Cases: scaled runs on the remote route
Command form: `"$LEGION_REMOTE_TEST" --ref <sha> --class build-nosandbox-spot --mem 8Gi --sh 'packages/envoy/internal/fanout/markcheck/remote-case.sh Copy15CRnn scaled'`.
Commits: 9f0bf623032ccdeb7c6c840d47d888e3635f458b (CR47, CR57-CR65); ab1646ae36d8e14f459944b3461120dfb995d860 (+ CR45, CR46, CR48,
CR49, CR51, CR53, CR67-CR69, CR73).

| Case | Scaled (9f0bf623) | Record |
| --- | --- | --- |
| CR47 | PASS 8.97 s | |
| CR58 | PASS 9.39 s | |
| CR59 | PASS 34.11 s | |
| CR63 | PASS 5.92 s | |
| CR60 | not run: the launcher's dry run timed out (exit 70, nothing submitted) | |
| CR62 | running | |

## Controls

## Departures (each case's doc comment states its own)
- CR39: the create is held between copy and record and settled at the batch bound, then the owner crashes, in place of a
  create refused for room and crashed before its write-back; the restart's reconcile meets the same copy of a create with no
  prior and no record (the lowest test's own mechanism, `crashedOne`).
- CR42, CR43, CR44: the deposed owner's put in flight is sent as a late put by the operator (as the lowest tests' `latePut`).
- CR57: the older release's owner is a replica with `Options.Marks` nil; "not gated" is read as the gate's acts going on
  (an absence retirement request in partition 0) while that owner keeps partition 1.
- CR59, CR64: "no gate" / "contexts retire for absence" read on fan-out's retirement requests (no catch-up runs on the rig).
- CR64: "wakes go on" are the project wakes (protocol.WakeAfter, 60 s) read through `scan.MarksHooks.ProjectWakeDecided`.
- CR67: the re-mark at N+1 is the owner's own, not prompted by a restore wake; the owner stand-in's clearing is the case's
  own request tracker (`crcRequests`), cleared by echo alone.
- CR68, CR73: EndKeyKeep (and CR68's tombstone keep) stated per case at 30 s / 2 min of a record run, so records are deleted
  within the case.
- CR48: the purge's hour stated at twice the alert's for, so the alert, judged at ReconcileHeld, fires before the purge.
- CR73: one restore of envoy_fanout serves both runs (its backup holds one record ended and one standing).

## Where to resume
