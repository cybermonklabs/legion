# Report: block mm-vcopy, worker VCopyC (INFRA-9512): case (15), CR37 to CR73

Status: in progress (continued at Main's word, no budget limit).
Workspace: `/legion/workspaces/cybermonklabs/legion/infra-9512`. Written by me: the case file
`packages/envoy/internal/fanout/markcheck/marks_vcopy15b_live_test.go` (natslive); new controls
`packages/envoy/internal/fanout/controls/mm-vcopy-cr{45,46,48,49,52,58,59,61,64,70,71,73}-*.patch` (listed below); and, at
Main's word, two fan-out fixes, test first: CR49 (`scan/marks_wakes.go`, one field in `scan/marks_loop.go`, one row in
`scan/marks_wakes_live_test.go`) and CR70 (`store/marks.go`'s `Marks.Record`, two sibling rows in
`scan/marks_restore_gate_live_test.go`). No commit or jj/git write in the shared tree. No Bazel. No control is applied in
the shared tree. RemoteTriage, MmRules20 and MmRecords9901 were asked before each scan/store edit (none had edits open in
the parts I changed). The shared tree also has `crcIdentity` decoding fanout-identity with INFRA-9901's
`DecodeFanoutIdentityRecord` (MmRules20's request); my worktree commits keep 31bcd028's decoder.
Remote worktree: `/legion/scratch/tmp/vcopyc.FNHY/tree` (git worktree), scratch ref `refs/heads/scratch/INFRA-9512-vcopyc`.

## Commits
- Older, on e4c1642c: 9f0bf623 (CR47, CR57-CR65), ab1646ae (+CR45-CR53 less CR47/CR50/CR52, CR67-CR69, CR73),
  c7fb4be2 (+CR37-CR44, CR50, CR52, CR55, CR56, CR66, CR70-CR72).
- 950b547635ab0fafd61911a2a058d20726347bb2 = snapshot 31bcd028 + my file, four controls (cr73 x2, cr45 x2) and
  `vcopyc-controls.sh` (scratch-only control runner at the repo root, not in the shared tree).
- **30539a1e7b4c9809801522aa4202592824c5f2aa** = 950b5476 + my file (CR41, CR42 retire flow, CR43 filler, CR49 id
  check, CR55 deposed-owner wait, CR56 stated window, CR62, CR64), the CR49 fix and row, the CR70 fix and rows, and the
  controls written since (cr46 x2, cr48, cr49, cr52 x3, cr58 x2, cr59, cr61, cr64 x3, cr70, cr71). The 31bcd028 API is kept
  (old `RewakeID`, old `CreateHeld`, old identity decoder).
- **549ca18e15127aaaadaf236a85ddc1d664145023** = 30539a1e + CR49 case: every reach of the first owner's wake-key create
  held (its loop's and its reconcile's both create the key, so with one held the reconcile's create made the key and the
  copy wake was legitimately keyed: the 950b5476 rig evidence for CR49 was confounded; the pod row proves the defect);
  CR49 row waits for the core's first weighing before the mail (at 30539a1e it failed on a second, lapse wake the first
  weighing owed, `marks_wakes_live_test.go:328`); CR72's answered-key checks.

## The file
- Written: TestMarksVCopy15CR37 to CR53, CR55 to CR73 (36 of 37). Not written: **CR54**. MmVproduction's turn-on helper
  (`TurnOnInputs`, `TurnOnRigOptions`, `NewTurnOnStack`, `Read`, `AwaitPassing`, in `markcheck/marks_vproduction_live_test.go`)
  is out of the shared tree until `Rig.StartListener` (MmListenerRig) and MmTurnon's `NewPolicyStore`/`Inputs.Stack` land;
  CR54 is to be written on it then.
- Helpers are `crc`-prefixed in my file. Uses VCopyB's copyrules.go, VCopyA's JudgeRule, and the vstorage file's
  `registered`, `markApplied`, `awaitRecord`, `endedBy`, `restoreMarks`, `awaitRestoreWake`.
- Vet: `/legion/scratch/tmp/impl9512/podgo.sh go -C /legion/scratch/tmp/vcopyc.FNHY/tree/packages/envoy vet -tags natslive ./internal/fanout/markcheck/`
  at 950b5476's tree → no output, exit 0.

## Scaled runs on the remote route
Chained form (Main's): `"$LEGION_REMOTE_TEST" --ref <sha> --class build-nosandbox-spot --mem 8Gi --deadline 12600 --out <log> --sh 'cd packages/envoy && for c in ...; do go test -tags natslive,markcheck_scaled -p 1 -parallel 1 -count=1 -v -timeout 10m -run "^TestMarksVCopy15${c}\$" ./internal/fanout/markcheck; done'`
(per-case `-timeout 10m`, so a stuck case prints its own FAIL line and the job goes on).
Jobs at 950b5476: S1 (CR60 CR62 CR64 CR65 CR45 CR46 CR48 CR49 CR51 CR53 CR67 CR68 CR69 CR73 CR50), log
`/legion/scratch/tmp/vcopyc.FNHY/rt-S1.log`; S2 (CR37-CR44 CR52 CR55 CR56 CR66 CR70 CR71 CR72), log `rt-S2.log`.

| Case | Scaled | Where |
| --- | --- | --- |
| CR37 | PASS 63.39 s | 950b5476 (S2) |
| CR38 | PASS 18.65 s | 950b5476 (S2) |
| CR39 | PASS 25.49 s | 950b5476 (S2) |
| CR40 | PASS 25.61 s | 950b5476 (S2) |
| CR41 | PASS 15.73 s | 30539a1e (S3). Earlier FAIL 576.56 s at 950b5476: the case wanted the raise ended (m) at N 2; the lowest test (TestRetireDecidesAWriteBacksPendingViewAtOnce) ends a written-back raise at the standing record's N (1) and a create over a tombstone at its own N; case fixed, and retire now commits the head's retirement first. |
| CR42 | PASS 101.66 s | 30539a1e (S3); PASS 101.90 s at 950b5476 |
| CR43 | PASS 29.96 s | 30539a1e (S3). Earlier FAIL 10.90 s at 950b5476: `:2178`/`:2232: put roles-fence of 64646 bytes ... message size exceeds maximum allowed` (my filler); now fills with small keys as the lowest test's fillMarks does. |
| CR44 | PASS 16.59 s | 950b5476 (S2) |
| CR45 | PASS 25.95 s | 950b5476 (S1) |
| CR46 | PASS 49.95 s | 950b5476 (S1) |
| CR47 | PASS 8.97 s | 9f0bf623 |
| CR48 | PASS 77.96 s | 950b5476 (S1) |
| CR49 | FAIL 8.46 s at 30539a1e (S3): `:1147: a wake stored before wake-key reads: the wakes ["envoy-fanout:marked_mail:13a7e61a..."] of ses_cr49_marked_1` — the case held only the first reach of the wake-key create, and the first owner's reconcile created the key, so that wake was legitimately keyed (same at 950b5476). Fixed in 549ca18e: every reach held. To rerun. The fan-out defect itself is proven by the pod row (below). | |
| CR50 | PASS 29.42 s | 950b5476 (S1) |
| CR51 | PASS 41.92 s | 950b5476 (S1) |
| CR53 | PASS 8.51 s | 950b5476 (S1) |
| CR57 | PASS 41.64 s | ab1646ae |
| CR58 | PASS 9.39 s | 9f0bf623 |
| CR59 | PASS 34.11 s | 9f0bf623 |
| CR60 | PASS 27.11 s | 950b5476 (S1); earlier FAIL at ab1646ae was the case's too-narrow planted set |
| CR61 | PASS 14.92 s | ab1646ae |
| CR62 | PASS 22.79 s | 30539a1e (S3). Earlier FAIL 18.12 s at 950b5476: run (a) read a record in a bucket that does not exist (`:599`), now fixed. |
| CR52 | FAIL 581.41 s at 950b5476 (S2): run 1 `:2860: ... gave up waiting for the restore wake of the recovered envoy_session_ends; last read: []` (empty envoy_fanout with envoy_session_ends recovered too: the log shows only the envoy_fanout flag wake, no `raised the reconcile's generation`, no ends rule line); runs 2-4 then hit the binary deadline. Not triaged to a cause; reported to Main. | |
| CR55 | FAIL 572.43 s at 30539a1e (S3): the deposed-owner wait worked; then `:2414: ... gave up waiting for the answer to ses_cr55_2's mark under 9896e7bb...` — the retry mark came right after the repair, before partition 1's reconcile had read the new identity, and with the CR70 fix its record read is refused (log: `the owner could not read a mark's record and copy; the owner's retry decides the mark ... a mark store's identity ... changed since the adapter opened`), as it should; the case sent one mark and no retry. Fixed in the shared tree: the retry is `crcMarkRetried` (asked again every 3 s, as the owner asks again). Earlier FAIL at 950b5476: the deposed off replica refused the mark off. | |
| CR56 | PASS 172.73 s (runs 50.48, 86.65, 35.61 s) | 30539a1e (S3). Earlier FAIL at 950b5476: run 2's takeover and touch landed after the 15 s scaled window; now the run states the window at 4 min of a record run. |
| CR63 | PASS 5.92 s | 9f0bf623 |
| CR64 | PASS 74.92 s (runs 64.58, 10.35 s) | 30539a1e (S3). Earlier FAIL at 950b5476: run 2 started a fresh replica whose guard could not probe the missing bucket; now as the lowest test (delete and purge under the running replica). |
| CR65 | PASS 3.52 s | 950b5476 (S1) |
| CR67 | PASS 10.70 s | 950b5476 (S1) |
| CR68 | PASS 57.64 s | 950b5476 (S1) |
| CR69 | PASS 7.90 s | 950b5476 (S1) |
| CR73 | PASS 19.06 s | 950b5476 (S1) |
| CR66 | PASS 66.57 s | 950b5476 (S2) |
| CR70 | PASS 19.70 s | 30539a1e (S3), with the CR70 fix. Earlier FAIL 5.97 s at 950b5476: `:2444: an answer to the end before marks-reconciled names the repair: answers [{EndAnswer:{... Absent:true}}]` (the fan-out defect). |
| CR71 | PASS 149.47 s | 950b5476 (S2) |
| CR72 | FAIL 574.93 s at 950b5476 (S2): run 1 `:2654: ... gave up waiting for the standing end key answered again after the restore ...; last read: 0`; run 2 hit the deadline. Cause: the case counted lane answers, but an answer again carries the first answer's id and ENVOY_NOTIFICATIONS merges it. Fixed in the shared tree: both runs read the answered key (answered_at after the restart, end_seq / ends_stream_id), as the lowest test does. To rerun at the next commit. | |
| CR54 | not written | |

## Controls
Form (Main's ruling): one remote job per batch at a pushed head runs `vcopyc-controls.sh <CRnn>:<control> ...`, which per
control logs `=== CONTROL <name>`, `git apply --check`/`git apply`, `git diff --stat`, the lowest test from the patch
header (with its FAIL lines) and the case as a record run (`-timeout ${CASE_TIMEOUT:-12m}`), then `git apply -R`.
None run yet.

Existing (60) for CR37-CR72: listed by `ls controls | grep -E 'mm-vcopy-cr(3[7-9]|[4-7][0-9])'`; each header names its
lowest test and command.

Written by me (each `git apply --check` clean on 31bcd028; none proven yet):
- mm-vcopy-cr45-no-wake-on-create (no wake for a key the process created itself; flag cleared all the same)
- mm-vcopy-cr45-no-wake-after-crash (wake only for a key the process created; the next owner after a crash stores none)
- mm-vcopy-cr46-wake-flag-clear (payFirstWake ignores first_wake_owed)
- mm-vcopy-cr46-extra-wake (a second restore wake under another id)
- mm-vcopy-cr48-no-alert (the reconcile_put series names no unreadable wake-key)
- mm-vcopy-cr52-no-ends-stream-id (walk reads an answered key under the current identity)
- mm-vcopy-cr52-delete-by-last-walk (scheduled delete acts on the walk's tuple, no fresh read or identity check)
- mm-vcopy-cr52-timer-identity-only (scheduled delete checks identity only, not the fresh answer tuple)
- mm-vcopy-cr58-removes-planted (partition 0 purges a planted markcopy itself)
- mm-vcopy-cr58-planted-stops-settle (a planted key stops the never-on settle)
- mm-vcopy-cr59-applies-mark and mm-vcopy-cr61-applies-late-mark (the gate takes any wake-key that reads, a planted or
  stale-none one among them; one diff, two named faults)
- mm-vcopy-cr64-branch-stops-copies / -retirements / -wakes (the before-buckets branch stops each)
- mm-vcopy-cr71-no-answered-written (no answered key written with the answer)
- mm-vcopy-cr73-no-tombstone and mm-vcopy-cr73-fixed-case (CR73 is new in v7; plan v66 names no control for it)
- mm-vcopy-cr49-wake-id-before-key (a mark wake keyed by the process key while wake-key does not read; lowest test
  TestTheWakeIsStoredOnTheCopysStore's new row, then TestMarksVCopy15CR49).
- mm-vcopy-cr70-answer-before-identity-reread (Record counts under the adapter's cached identity; lowest tests the two
  RightAfter rows, then TestMarksVCopy15CR70).
- Re-cut at Main's word (not mine; header unchanged): `controls/mm-wakes-takes-project-wake.patch`, whose context in
  `scan/marks_wakes.go` the CR49 change moved: hunk 1 at `routeWakes` (now line 27), hunk 2 now in `putMarkWakes`
  (`p.marks.view` in place of `l.view`). `patch --dry-run -p1` clean on the shared tree, `git apply --check` clean on the
  worktree; its failing run against TestMarkWakesAndProjectWakesUseDifferentLanes is in job L2 (below).

## CR49 fan-out fix (Main: "you fix it, test first")
- Defect: `Partition.storeMarkWakes` keyed every mark wake by `marksLoop.answerKey`, which falls back to the process key
  while wake-key does not read (and while the owner's setting is off or its start guard has not answered). Copy rules v7:
  "no partition sets a wake id before the key reads, so every owner uses the one stored key" (CR49).
- Row (red first): `TestTheWakeIsStoredOnTheCopysStore/a copy wake while wake-key does not read waits for the key`
  (`scan/marks_wakes_live_test.go`): a standing mark, wake-key purged under the running owner, a copy: no wake for 3 s;
  then a new wake-key: the copy wake under `marks.WakeID(newKey, ...)` alone. Placed by the wakes tests nearest
  `storeMarkWakes` (Main allowed either), not in TestEachWakeKeyCreateStoresTheRestoreWake, whose zero world has no
  copy-wake helpers. **Red, seen** (pod, worktree with the row and without the fix, bg_786, 529 s wall in the queue):
  `/legion/scratch/tmp/impl9512/podgo.sh go -C /legion/scratch/tmp/vcopyc.FNHY/tree/packages/envoy test -tags natslive -p 2 -parallel 1 -count=1 -timeout 300s -run '^TestTheWakeIsStoredOnTheCopysStore$/^a_copy_wake_while_wake-key_does_not_read_waits_for_the_key$' ./internal/fanout/scan/`
  → `marks_wakes_live_test.go:318: a wake of ses_cr49_0 stored while wake-key does not read: the owner's lane holds the wakes [{id:envoy-fanout:marked_mail:b8fed8cf... seq:9 ...}]`, `--- FAIL: TestTheWakeIsStoredOnTheCopysStore/a_copy_wake_while_wake-key_does_not_read_waits_for_the_key (14.90s)`.
- Fix: `storeMarkWakes` reads wake-key (`wakeIDKey`: the marks store's `ReadFanoutKey`, no setting/guard condition, no
  fallback); where it does not read, `holdWakes` keeps the wakes in `marksLoop.heldWakes` (a map by what keys each id; a
  re-wake by session, lane and P) and starts one `flushHeldWakes`, which reads the key each `zeroEvery` (1 s, partition
  clock and real time) until it reads, then stores every held wake under it, decided at that time (so a held re-wake takes
  the interval of its store, and re-wakes held across intervals go as one). Ends with the partition (`p.running`).
  MmRecords9901 changed the shared tree's `RewakeID` call to INFRA-9901's form (with P); the worktree keeps the old call.
  Green run and control: remote job L1 at 30539a1e (below).
- What keeps the process-key fallback: `answerKey` (mark answers, refused-off answers) and the restore's end (c) answer in
  `marks_restore.go`: copy rules v7 line 172, "Answer ids, also before the key reads, are spec component 2" (Decision 3's
  per-process 32 random bytes). Unchanged.
- CR49 case changed: in place of counting exactly one new wake, every wake of the session after the empty start must carry
  an id keyed by the stored key (its copy wake's `WakeID(key, sid, lane, P, mail)` or a `RewakeID` of an interval the case
  spans), each id once; the restore-wake checks are unchanged. Reason: after the fix the frozen first owner holds its copy
  wake, the second owner's first absence check stores a re-wake, and a late flush by the deposed owner under the stored key
  is a distinct wake the rules allow.

## CR70 fan-out fix (Main: "(a), and you fix it as for CR49, test first")
- Defect: the marks gate judges by the adapter's identity (`store.Marks`, read again each minute; the reconcile reads the
  identities each 5 s), but a record read goes to whatever stream holds the bucket now, so right after a repair an end is
  answered (CR70: "absent") and a mark decided against the repaired bucket under the old gate; its writes would land too,
  since the adapter's cached identity still equals the one it opened with.
- Rows (red first): sibling top-level tests (RemoteTriage keeps each top-level test under ~25 s; the run regex
  `^TestTheGateOpeningReadsTheEndsAgainAgainstARecordTheRepairLost` covers all three):
  `TestTheGateOpeningReadsTheEndsAgainAgainstARecordTheRepairLostEndRightAfter` (an end put right after the repair: no
  answer within 7 s, then, once the reconcile is released, answered ended (a) at N 1 against the record written forward)
  and `...MarkRightAfter` (a mark at N 2 right after the repair: no answer and no record in the repaired bucket within 7 s,
  then the owner's retry applied once marks-reconciled names the repair). Shared body `gateOpeningReadsTheEndsAgain`,
  new `gateRow.after`. The red run is the control run of job L1: the control `mm-vcopy-cr70-answer-before-identity-reread`
  restores the old `Record` exactly.
- Fix (`store/marks.go`): `Marks.Record` reads envoy_session_marks' identity at the leader after the record read
  (`confirmOpened`, one STREAM.INFO) and counts the read only where it equals the identity the adapter opened with (the one
  the reconcile's gate judged: the reconcile drops the adapter and shuts the gate once the identity moves). Where it moved,
  the adapter's current identity takes the read (every write refused at once) and the read answers
  `ErrMarksIdentityChanged`; every caller already treats a failed record read as no act: the mark is set back with no
  answer (owner's retry), the end goes to the retry list, retire, removals and the reconcile try again.
- Paths checked: the mark decision (`apply` → `readMark`), the end step (`applyEnd` → `readMark`; `endOverLanded`), retire
  (`marks_moveback.go` → `readMark`), removals (`readMark`), the reconcile's `readSession` (`Record`). The absence release
  (`readReleased`) reads no record of envoy_session_marks: it weighs the session's in-memory view and reads
  envoy_context_records and envoy_session_ends, so it has no such window. `ReadRecordsUpTo` (the reconcile's fenced batch
  read) is unchanged: the reconcile reads the identities itself before it.
- Control: `mm-vcopy-cr70-answer-before-identity-reread` (Record back to the adapter's cached identity) → the two rows,
  then TestMarksVCopy15CR70.

## Departures (each case's doc comment states its own)
- CR39: the create is held between copy and record and settled at the batch bound (crcBound), then the owner crashes, in
  place of a create refused for room and crashed before its write-back; the restart's reconcile meets the same copy.
- CR42, CR43, CR44: the deposed owner's put in flight is sent as a late put by the operator (as the lowest tests' latePut).
- CR57: the older release's owner is a replica with `Options.Marks` nil; CR55: partition 0's owner has its flag off.
- CR57, CR59, CR64: absence retirement read on fan-out's retirement requests (no catch-up runs on the rig).
- CR64: "wakes go on" are the project wakes (protocol.WakeAfter) read through `scan.MarksHooks.ProjectWakeDecided`.
- CR67: the re-mark at N+1 is the owner's own, not prompted by a restore wake; the stand-in's clearing is the case's tracker.
- Stated per-case settings: EndKeyKeep 30 s (CR66, CR68, CR71, CR73), 4 min (CR72), 1.5 ReWake (CR52); CR68 tombstone keep
  2 min; CR48 purge hour 2 x ReconcileHeld; CR56 RepairReportPoll = ReWake/3 (each of a record run; scaled by AtScale).
- CR73: one envoy_fanout restore serves both runs. CR71 run 1: crash after the answer, the end key then deleted as fan-out's
  delete does; run 2's failed delete is an end-key delete failed once (`crcDeleteFailsOnce`, as the lowest test).
- Size: cases that wait EndKeyKeep, the re-wake interval or the absence bound exceed 60 s scaled (CR37 63 s, CR52, CR71...).

## Where to resume
0. L1 at 30539a1e finished (`rt-L1.log`, 2676.78 s wall): vet `VET-OK`; `ok github.com/sjawhar/envoy/internal/fanout/store 1285.917s` (the whole store package's natslive tests with the CR70 fix); every TestTheGateOpeningReadsTheEndsAgain* PASS incl. EndRightAfter (12.78 s) and MarkRightAfter (12.74 s). **CR70 control proven**: under `mm-vcopy-cr70-answer-before-identity-reread`, `marks_restore_gate_live_test.go:166: right after the repair, before the gate has read it: fan-out answered the end key ... Absent:true ..., want no answer` (`--- FAIL: ...EndRightAfter (4.97s)`), `:169: ... fan-out answered the mark ... Applied:..., want no answer` (`--- FAIL: ...MarkRightAfter (5.74s)`), and the case `marks_vcopy15b_live_test.go:2482: an answer to the end before marks-reconciled names the repair: answers [{EndAnswer:{... Absent:true ...}}]` (`--- FAIL: TestMarksVCopy15CR70 (6.69s)`). CR49 control at 30539a1e: its row fails with the expected `marks_wakes_live_test.go:318: a wake of ses_cr49_0 stored while wake-key does not read`, but the row and the case also failed there without it, so CR49's control is shown again in L2. TestEachWakeKeyCreateStoresTheRestoreWake failed only for lack of RemoteTriage's row fix (in 62878046 on).
0b. L2 at 44925f7d finished (`rt-L2.log`, 475.11 s wall): vet `VET-OK`; `--- PASS: TestTheWakeIsStoredOnTheCopysStore (19.52s)` (the CR49 row green with the fix) and TestEachWakeKeyCreateStoresTheRestoreWake PASS, `ok ... scan 62.154s`. Re-cut `mm-wakes-takes-project-wake` fails its test: `marks_wakes_live_test.go:253: the owner's lane holds the wake {Session:ses_lanes_marked_0 ...} ..., which no WriteMarkWake owes`, `:259: no project wake of ses_lanes_marked_0 reached its project path` (and the other sessions), `--- FAIL: TestMarkWakesAndProjectWakesUseDifferentLanes (4.85s)`. CR49 control: row `marks_wakes_live_test.go:319: a wake of ses_cr49_0 stored while wake-key does not read ...` (`--- FAIL: TestTheWakeIsStoredOnTheCopysStore (12.99s)`), case `marks_vcopy15b_live_test.go:1168: a wake stored before wake-key reads: the wakes ["envoy-fanout:marked_mail:92888624..."] of ses_cr49_marked_1` (`--- FAIL: TestMarksVCopy15CR49 (7.22s)`); the case's line counts once S4 shows CR49 passing without the control at 44925f7d.
0c. Record runs R3 at 44925f7d finished (`rt-R3.log`, 509.53 s wall, exit 0), each `--- PASS`: CR62 22.89 s, CR70 18.40 s, CR44 17.71 s, CR73 42.07 s, CR61 14.99 s, CR58 8.92 s, CR67 12.24 s, CR69 6.93 s, CR63 5.49 s, CR65 3.38 s.
0d. S4 at 44925f7d finished (`rt-S4.log`, 816.49 s wall, exit 0), scaled: `--- PASS: TestMarksVCopy15CR49 (175.42s)`, `--- PASS: TestMarksVCopy15CR55 (23.73s)`, `--- PASS: TestMarksVCopy15CR72 (202.65s)` (runs 70.15 s, 132.50 s). With L2, **CR49's control is proven** (its row and its case fail under it, both pass without it at 44925f7d).
1. Remote jobs in flight (each dies with my session; logs under `/legion/scratch/tmp/vcopyc.FNHY/`):
   L1 at 30539a1e (`rt-L1.log`: store package natslive tests, since Record makes one more STREAM.INFO, then the CR49 and
   CR70 controls; the CR49 control there is void, as the CR49 row itself failed at 30539a1e); L2 at 44925f7d (`rt-L2.log`:
   vet, CR49 row and TestEachWakeKeyCreateStoresTheRestoreWake green, the re-cut mm-wakes-takes-project-wake against
   TestMarkWakesAndProjectWakesUseDifferentLanes, the CR49 control); S4 at 44925f7d (`rt-S4.log`: scaled CR49, CR55,
   CR72); record runs R1/R2/R3 at 44925f7d (`rt-R1.log` CR56 CR42 CR48 CR57 CR50 CR39 CR40 CR41 CR60 CR38 CR53;
   `rt-R2.log` CR71 CR64 CR66 CR37 CR68 CR46 CR51 CR59 CR43 CR45 CR47; `rt-R3.log` CR62 CR70 CR44 CR73 CR61 CR58 CR67 CR69
   CR63 CR65). Rerun any lost one with the same command (in this report's form) at 44925f7d.
2. Still to do: record runs of CR49, CR55, CR72 once scaled passes; CR52 run 1 (untriaged, reported to Main); controls in
   batches of `vcopyc-controls.sh CRnn:<control> ...` at the pushed head (the CR37-CR73 controls, at most two jobs).
3. CR54 once MmVproduction's helper is back in the shared tree (not there at 14:20Z).
