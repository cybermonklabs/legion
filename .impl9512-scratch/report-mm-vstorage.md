# Report: block mm-vstorage (INFRA-9512), worker MmVstorage

Status: stopped by Main's notice (pod replaced at 08:49Z) during research. No file written in the shared tree,
no test run, no remote run, no commit or push. The only output is this report.

## Done
- Read: brief-common.md, brief-mm-vstorage.md, blocks/mm-vstorage.md, rows-mm-vstorage.md, rows-header.md,
  _check-rows.md rows 21-27, _global-constraints.md, _how-confirm.md, Verification v17 `marks-v-storage`,
  report-mm-vmail.md, markcheck's rig.go, remote-case.sh, scaled.go, main_live_test.go, the vmail cases.
- Asked MmVmailB (08:3xZ) to let `remote-case.sh` run my cases: accept a case `^[A-Z][A-Za-z0-9]*$` and run
  `^TestMarksV${case}$` (so `remote-case.sh StorageRepair scaled` runs TestMarksVStorageRepair), keeping the numeric
  form as TestMarksVMail<case>. No answer yet. Without it, a `--sh` job can run
  `cd packages/envoy && go test -tags natslive[,markcheck_scaled] -p 1 -parallel 1 -count=1 -v -timeout 90m -run '^TestMarksVStorage<Name>$' ./internal/fanout/markcheck`.

## Facts found (for the next worker)
- Every `controls/mm-vstorage-*.patch` the rows name already exists (kind-unlisted, the four paging ones,
  no-copies, and the sizing and checkpoint ones). None is mine to write.
- Checkpoint and sizing clauses: list only (mm-wire's and mm-topology's tests and controls; mm-topology's failing
  lines are in report-mm-topology.md lines 95-101; mm-store's paging failing lines in report-mm-store.md lines 81-84;
  mm-restore's no-copies line in report-mm-restore-c.md line 82).
- Lowest-level tests: `TestAPagedListingAcceptsOnlyOneSequence` (internal/bus, no tag);
  `TestEveryPersistedFanoutKindHasACapacityTerm` (topology, natslive); `TestTheFanoutMarkRowsCountTheirTerms`
  (topology); `TestARepairLosesNoAppliedMark` (scan, natslive, `-timeout 300s`); `TestTheReconcileDecisionTable`
  (marks); `TestAnEndKeyRefusedFullIsPutAgain` (fanouttest, natslive). Each patch header has its exact command.
- Rig helpers to use: `StartRig`, `FanoutOptions`, `StartFanout`, `AwaitMarksOn`, `Context`, `Mark`, `Record`,
  `Lane`, `AnswersTo`, `Copies`, `Kept`, `Fanout.Scrape`, `Fanout.Stop`, `Fanout.Proxy`; `RigOptions.Owners` for a
  second (gone) owner; `unhandledHour(t, s)` in marks_vmail1_live_test.go gives the hour alert's threshold.
  fanouttest: `NewOwner`/`Owner.End` (re-puts on 10077, `EndsRefusedFull`), `NewOperator(...).End(ctx, owner, sid,
  mark, actor, binding)` (refuses where the record names that binding at mark or a higher N, so end at N 2 over a
  record at N 1, as scan's putOpEnd(t, sid, 1, 2)), `SnapshotBucket`, `RestoreBucket`, `RestoreMarks`
  (`RestoreMarksOptions{Proxies, MarksAlone}`, then `Lift`), `HeadContext.Retire()` for end (c).
- The rig takes no ends byte limit (`RigOptions` has none); set it in the case by the operator's stream update of
  `KV_envoy_session_ends` MaxBytes, or ask MmVmailB for `RigOptions.EndsMaxBytes`. The end reader's filter is
  `$KV.envoy_session_ends.end.>`, so `fill.<i>` filler keys are never read by fan-out.
- No exported form matcher in topology: copy `formMatches` (topology/fixed_infra-8633_live_test.go:274) into the
  case file. List envoy_fanout with fan-out stopped (it commits every second, which moves ListSubjects' pair), and
  retry until the listing answers.
- `marks-repair.<p>` is written at the repair window's begin; `marks-repair` by partition 0 after the window
  (RestoredWindow) plus `RepairReportPoll` (the rig leaves it at 1 min).
- Undecodable record → `markheld.<sid>`: operator puts `{"v":1,"not":"a mark"}` on `mark.<sid>`, then the owner marks
  N 2 (scan's "an undecodable record at the decision of a mark and of an end").

## Design (not written)
File `packages/envoy/internal/fanout/markcheck/marks_vstorage_live_test.go` (`//go:build natslive`), five tests:
1. TestMarksVStorageFanoutKeysHaveForms: mark applied+answered (markcopy, wake-key); end (a) by owner (answered.<o>.<sid>);
   operator .op end on a second session (answered.<o>.<sid>.op); wait EndKeyKeep for the tombstone in markcopy.<sid>;
   undecodable record + raise (markheld); snapshot+RestoreMarks of envoy_session_marks with Lift, wait restore wake,
   marks-reconciled, marks-repair.0 and marks-repair; stop fan-out; ListSubjects of KV_envoy_fanout `$KV.envoy_fanout.>`;
   each key matches exactly one FanoutStateBucket form; the mark rows' counts are R/T/R+T/2×EndKeysMaxCount as
   TestTheFanoutMarkRowsCountTheirTerms says. Control kind-unlisted.
2. TestMarksVStoragePagedListing: no fan-out; 100,001 `mark.<sid>` keys put async by the operator into envoy_session_marks;
   a bus.Client through a testnats.Proxy rewriting `$JS.API.STREAM.INFO.KV_envoy_session_marks` to count rounds/pages;
   runs: plain (1 round, 2 pages, closing read), a key created between pages that sorts first (2 rounds), a key deleted
   by STREAM.MSG.DELETE between pages that sits in page 1 (2 rounds), and a stand-in last page that adds a key written
   after its state (closing read lists again). Each listing equals the stream's keys, Messages = len, LastSeq = stream's.
   Controls: the four paging patches.
3. TestMarksVStorageEndsFull: ends at a test limit, fill with `fill.<i>` until 10077, Owner.End(a) refused full, record
   still standing, delete fillers, end stored and the record ended (a).
4. TestMarksVStorageRestore: owners RigOwner + "gone"; session B marked by "gone" with a waiting unhandled message, then
   "gone" stopped; snapshot the three buckets; session A marked by RigOwner after it (no mail); operator ends B at N 2;
   stop fan-out; RestoreMarks + RestoreBucket(ends, fanout); start fan-out; pass: restore wake on both lanes, A's and B's
   contexts Kept past AbsenceBound, B standing with the unhandled-age series past unhandledHour, then the operator ends
   B again and it reads ended.
5. TestMarksVStorageRepair: marks S, C, O applied; snapshot marks; new mark N applied, C ended by its context's Retire
   (c), O by the operator (b, N 2); RestoreMarks MarksAlone with Proxies [f.Proxy], Lift, wait marks-reconciled naming
   the new identity; S and N stand as written (owner, binding, N, publication id), C and O read ended or absent.
   Control no-copies. Its scaled run time goes in the handoff note.

## Where to resume
1. Read MmVmailB's answer on remote-case.sh (or use the plain `--sh` go test line above).
2. Write the five tests above (TDD: compile with `go -C packages/envoy vet -tags natslive ./internal/fanout/markcheck/`
   and with `natslive,markcheck_scaled`; no case runs in the pod).
3. Pod, one at a time, by name: the six lowest-level tests, then each control against its lowest test
   (apply --check, apply, run, see FAIL, apply -R).
4. Remote: worktree under $TMPDIR at `origin/scratch/INFRA-9512-implementer` (after `git fetch origin
   scratch/INFRA-9512-implementer`), copy the file in, commit, push only `refs/heads/scratch/INFRA-9512-vstorage`;
   each case scaled then record:
   `"$LEGION_REMOTE_TEST" --ref <sha> --class build-nosandbox-spot --mem 8Gi --sh 'packages/envoy/internal/fanout/markcheck/remote-case.sh Storage<Name> [scaled]'`;
   then each control at a control commit (head + patch): kind-unlisted on FanoutKeysHaveForms, the four paging ones on
   PagedListing, no-copies on Repair.
5. vet and gofmt clean; report each pass/fail line and TestMarksVStorageRepair's scaled time.

# Second worker (MmVstorageB)

Started 2026-12-25 after the pod's replacement. Worktree `/legion/scratch/tmp/vstorage.4uof/tree` (git worktree of
`/legion/repos/github.com/cybermonklabs/legion`, detached at snapshot e7344dba). Only push: `refs/heads/scratch/INFRA-9512-vstorage`.

## Written
- `packages/envoy/internal/fanout/markcheck/marks_vstorage_live_test.go` (shared tree; natslive): the five cases
  `TestMarksVStorageFanoutKeysHaveForms`, `TestMarksVStoragePagedListing`, `TestMarksVStorageEndsFull`,
  `TestMarksVStorageRestore`, `TestMarksVStorageRepair`, and their helpers (registered, markApplied, ownerEnd,
  awaitRecord, endedBy, fanoutKey, awaitFanoutKey, restoreMarks, awaitRestoreWake, decodes, formMatches, pageCounter).
- MmVmailC added `RigOptions.MarksMaxBytes/EndsMaxBytes` (EndsFull uses EndsMaxBytes 4096) and fixed remote-case.sh to
  run `^TestMarksV<arg>$` (at e7344dba it ran `^TestMarksVMail<arg>$`, so a Storage run there proves nothing).

## Where to resume
(kept current below)

## Scratch commit and remote runs (in flight)
- 65e94ea9021b7082ac07fd7911450c05bbeb922a = e7344dba + the shared tree's markcheck rig.go, remote-case.sh,
  marks_vmail1_live_test.go and my marks_vstorage_live_test.go; pushed to `refs/heads/scratch/INFRA-9512-vstorage`.
- vet (`go -C packages/envoy vet -tags natslive -p 2 ./internal/fanout/markcheck/` and with
  `natslive,markcheck_scaled`) → rc=0, no output; `gofmt -l packages/envoy/internal/fanout/markcheck/` → empty.
- Started at 65e94ea9, scaled, each `"$LEGION_REMOTE_TEST" --ref 65e94ea9021b7082ac07fd7911450c05bbeb922a --class
  build-nosandbox-spot --mem 8Gi --sh 'packages/envoy/internal/fanout/markcheck/remote-case.sh Storage<Case> scaled'`,
  logs `/legion/scratch/tmp/vstorage.4uof/rt1-<case>-scaled.full.log`: Repair, FanoutKeysHaveForms, PagedListing,
  EndsFull, Restore.

## Lower-level tests in the pod (worktree at 65e94ea9, one go test at a time, -parallel 1)
- `go -C packages/envoy test -p 2 -parallel 1 -count=1 -v -run '^TestAPagedListingAcceptsOnlyOneSequence$' ./internal/bus/`
  → `--- PASS: TestAPagedListingAcceptsOnlyOneSequence (4.16s)`, `ok ... internal/bus 4.229s`.
- `go -C packages/envoy test -tags natslive -p 2 -parallel 1 -count=1 -v -run '^(TestEveryPersistedFanoutKindHasACapacityTerm|TestTheFanoutMarkRowsCountTheirTerms)$' ./topology/`
  → `--- PASS: TestTheFanoutMarkRowsCountTheirTerms (0.00s)`, `--- PASS: TestEveryPersistedFanoutKindHasACapacityTerm (0.00s)`.
- `go -C packages/envoy test -tags natslive -p 2 -parallel 1 -count=1 -v -timeout 300s -run '^TestARepairLosesNoAppliedMark$' ./internal/fanout/scan/`
  → `--- PASS: TestARepairLosesNoAppliedMark (64.95s)` (rows 21.20 / 15.19 / 10.16 / 18.39 s).
- `go -C packages/envoy test -p 2 -parallel 1 -count=1 -v -run '^TestTheReconcileDecisionTable$' ./internal/fanout/marks/`
  → `--- PASS: TestTheReconcileDecisionTable (0.01s)`.
- `go -C packages/envoy test -tags natslive -p 2 -parallel 1 -count=1 -v -run '^TestAnEndKeyRefusedFullIsPutAgain$' ./internal/fanout/fanouttest/`
  → `--- PASS: TestAnEndKeyRefusedFullIsPutAgain (5.30s)`.

## Controls against their lowest test in the pod (worktree; git apply --check, apply, run, apply -R)
- mm-vstorage-kind-unlisted → `fixed_infra-8633_live_test.go:102: markcopy.ses_a of envoy_fanout matches 0 persisted kinds,
  want one: a kind fan-out persists with no capacity term` / `--- FAIL: TestEveryPersistedFanoutKindHasACapacityTerm (0.02s)`.
- mm-vstorage-unavailable-on-page → `subject_listing_test.go:299: the listing failed: bus: list the subjects of stream LISTING_0
  ... NATS is unreachable: 3 rounds of the listing were refused` / `--- FAIL: TestAPagedListingAcceptsOnlyOneSequence (5.48s)`.
- mm-vstorage-pages-at-two-sequences → `subject_listing_test.go:310: the listing holds map[...k1 k2 k3] at last sequence 4 with 4
  messages, want map[...k0 k1 k2 k3] at 4 with 4` / `--- FAIL: TestAPagedListingAcceptsOnlyOneSequence (5.01s)`.
- mm-vstorage-no-closing-read → `subject_listing_test.go:289: the listing opened 1 rounds of [2] filtered pages and made 0
  closing reads, want 1 rounds of [2] and 1 closing reads` (and :294 `want ErrUnavailable`) / `--- FAIL:
  TestAPagedListingAcceptsOnlyOneSequence (9.38s)`.

## Scaled runs at 65e94ea9 (remote, build-nosandbox-spot, 8Gi)
- StorageRepair scaled → `--- PASS: TestMarksVStorageRepair (11.57s)`, `ok ... markcheck 11.597s`, exit 0.
  **Handoff note: TestMarksVStorageRepair's scaled run is 11.57 s** (the job took 629 s wall with clone and build).
- StorageEndsFull scaled → `--- PASS: TestMarksVStorageEndsFull (6.91s)`, exit 0.
- StoragePagedListing scaled → `--- PASS: TestMarksVStoragePagedListing (6.12s)`, exit 0.
- FanoutKeysHaveForms and Restore scaled: running.
- Record runs of Repair, EndsFull and PagedListing at 65e94ea9: started (logs rt1-<case>-record.full.log).
- mm-vstorage-last-seq-alone → `subject_listing_test.go:310: the listing holds map[...k1 k2 k3] at last sequence 3 with 3
  messages, want map[...k2 k3] at 3 with 2` / `--- FAIL: TestAPagedListingAcceptsOnlyOneSequence (10.59s)`.
- StorageFanoutKeysHaveForms scaled → `--- PASS: TestMarksVStorageFanoutKeysHaveForms (260.90s)`, exit 0 (job 396 s,
  memory peak 1.86 GiB). Its record run started at 65e94ea9 (rt1-forms-record.full.log).

## Checkpoint and sizing clauses (listed for the check result; nothing new run, as the brief says)
- Checkpoint (mm-wire's, through `//packages/envoy/listenerwire:listenerwire_test`'s natslive label at the head):
  `TestTheLargestFanoutCheckpointEncodesWithinItsStatedBytes` and `TestEveryFanoutWireTypeRoundTripsItsCommittedVector`
  (`go -C packages/envoy test -tags natslive -count=1 -run '^(…)$' ./listenerwire/`), with the committed vectors with
  and without `ends_frontier_at` and the earliest-time vector, `FanoutCheckpointMaxBytes` 1832 (1780 + 52), codec version 3.
  Controls, each recorded on that label at its control commit (patch headers name the command):
  `mm-vstorage-checkpoint-bound-unraised`, `-codec-version-unraised`, `-frontier-wide-time` → the bound test;
  `-frontier-dropped-on-decode`, `-earliest-as-zero` → the round-trip test. Failing lines found in the reports here:
  checkpoint-bound-unraised `fanout_live_test.go:321: the largest checkpoint encodes to 1832 bytes, want
  FanoutCheckpointMaxBytes = 1780` (report-mm-pending.md:107); earliest-as-zero and frontier-dropped-on-decode against
  mm-frontier's `TestTheEarliestFrontierRoundTrips` (report-mm-frontier.md:71). mm-wire's own report is not in
  /legion/scratch/tmp/impl9512, so the other failing lines are not listed here.
- Sizing (INFRA-9901's vectors, recorded at the head): `TestMarkRecordsMaxCountVectors`, `TestTombstonesMaxCountVectors`,
  `TestEndKeysMaxCountVectors`, `TestTheMarkStoresNeedCoversTheirTerms`, `TestFanoutMarkTermsVectors` (topology), with
  controls 500-marks, end-key-per-mark, 120h-window → TestTheMarkStoresNeedCoversTheirTerms; 21700-copies →
  TestFanoutMarkTermsVectors; starts-alone, no-marked-at-opening → TestMarkRecordsMaxCountVectors (mm-topology's failing
  lines: report-mm-topology.md). The rows of envoy_session_marks/ends in INFRA-7052's table: waiting on INFRA-7052.
- mm-vstorage-no-copies → `marks_restore_repair_live_test.go:55: testwait: TestARepairLosesNoAppliedMark/from_a_backup_before_the_ends:
  gave up waiting for marks-reconciled to name envoy_session_marks' identity 17454d8a… 30s before the test binary's
  deadline; last read: {MarksStreamID: FanoutStreamID:7f34… Generation:2}` / `--- FAIL: TestARepairLosesNoAppliedMark
  (296.95s)` (the later rows then failed at the binary's deadline). On this tree the control stops the reconcile from
  settling under the new identity, where MmRestoreC's run (report-mm-restore-c.md:82) failed at `:57`, the lost mark;
  either way the test fails. Its case run on Repair therefore fails only at the wait's give-up: run it scaled (30 m bound).

## Record runs at 65e94ea9
- StoragePagedListing → `--- PASS: TestMarksVStoragePagedListing (5.61s)`, exit 0.
- StorageEndsFull → `--- PASS: TestMarksVStorageEndsFull (7.09s)`, exit 0.
- StorageRepair → `--- PASS: TestMarksVStorageRepair (21.01s)`, exit 0.
- FanoutKeysHaveForms record run: running.

## Control commits (chain on 65e94ea9; each commit's tree = 65e94ea9 + that patch alone; tip pushed to my ref)
- kind-unlisted 58ade5f9185df9998451299d7f887f30668723c6
- unavailable-on-page b68cf934f159d6a52d00d6afa7ce14784c6f00ba
- pages-at-two-sequences 5ee59544f3636054c0bd0335c1c7e1b2a71232a9
- no-closing-read 6070586583eb9b7969807f734ceaa6fe7f908a11
- last-seq-alone 66fc47a1e648699506cda4c04cc05eaacad3c7ea
- no-copies 2c0de0367abb4dde052bcf226fe0c52603de1c8a
- Control case runs started (each `"$LEGION_REMOTE_TEST" --ref <control sha> --class build-nosandbox-spot --mem 8Gi --sh
  'packages/envoy/internal/fanout/markcheck/remote-case.sh <case> [scaled]'`, logs rt1-ctl-<name>.full.log):
  kind-unlisted@58ade5f9 StorageFanoutKeysHaveForms; unavailable-on-page@b68cf934, pages-at-two-sequences@5ee59544,
  no-closing-read@60705865, last-seq-alone@66fc47a1 StoragePagedListing; no-copies@2c0de036 StorageRepair scaled.

## Control case runs (remote)
- pages-at-two-sequences @5ee59544 on StoragePagedListing (record) → exit 1:
  `marks_vstorage_live_test.go:352: a key created between the pages, sorting into the first: the listing of 100001 keys at
  last sequence 100002 with 100002 messages misses 1 keys [$KV.envoy_session_marks.mark.ses_created_between_pages] ...`
  (and :327 rounds [2] for [2 2]; the delete run also fails at :352) / `--- FAIL: TestMarksVStoragePagedListing (5.58s)`.
- no-closing-read @60705865 on StoragePagedListing (record) → exit 1:
  `marks_vstorage_live_test.go:352: a key written after the last page's state was read: the listing of 100001 keys at last
  sequence 100002 with 100001 messages misses 1 keys [$KV.envoy_session_marks.mark.ses_written_after_the_last_page] ...`
  (and :327, 0 closing reads in every run) / `--- FAIL: TestMarksVStoragePagedListing (5.69s)`.
- last-seq-alone @66fc47a1 on StoragePagedListing (record) → exit 1:
  `marks_vstorage_live_test.go:352: a key of the first page deleted by STREAM.MSG.DELETE between the pages: the listing of
  100002 keys at last sequence 100002 with 100002 messages misses 0 keys [] and holds 1 others
  [$KV.envoy_session_marks.mark.ses_paged_000005=1]; the stream holds 100001 keys ...` / `--- FAIL: TestMarksVStoragePagedListing (5.51s)`.
- unavailable-on-page @b68cf934 on StoragePagedListing (record) → exit 1:
  `marks_vstorage_live_test.go:323: the stored keys: the listing failed: bus: list the subjects of stream
  KV_envoy_session_marks under $KV.envoy_session_marks.mark.> from its leader: NATS is unreachable: 3 rounds of the listing
  were refused` / `--- FAIL: TestMarksVStoragePagedListing (4.88s)`.
- no-copies @2c0de036 on StorageRepair (scaled) → exit 1:
  `marks_vstorage_live_test.go:624: after the repair ses_repair_new's record reads {...} (found false); want it standing as
  its owner last wrote it: {Owner:theorem-session ... N:1 PublicationID:93828bc1...}` (and the same for
  ses_repair_standing) / `--- FAIL: TestMarksVStorageRepair (21.14s)`. On the rig the reconcile settles under the control
  and loses both standing marks, so the case fails at its assertion, not at a wait.

## Where to resume (MmVstorageB, stopped at the request budget, ~09:57Z)
Every run below is `"$LEGION_REMOTE_TEST" --ref <sha> --class build-nosandbox-spot --mem 8Gi --out <log> --sh
'packages/envoy/internal/fanout/markcheck/remote-case.sh <case> [scaled]'`, async, timeout 3600. Worktree
`/legion/scratch/tmp/vstorage.4uof/tree` (HEAD 2c0de036, the control chain tip; my ref's tip). Head of the cases: 65e94ea9.
Still running when I stopped (they die with my session; start each again):
1. `StorageRestore scaled` at 65e94ea9021b7082ac07fd7911450c05bbeb922a. NOT PASSING YET: from its start at 09:31:41 the
   case logged nothing past fan-out's first gate for 23+ minutes, so it waits in its first phase (before the restore:
   the gone owner's Suspend of ses_restore_waiting, the AwaitItems of that session's daemon copy, the checkpoint wait, the
   three snapshots, the later mark or the operator's end). Its give-up line (about 10:01Z, in
   `/legion/scratch/tmp/vstorage.4uof/rt1-restore-scaled.full.log`) names the wait; read it before changing the case.
   The gone owner's mark and a daemon copy to a second owner's context are the steps no passing case has shown yet.
2. `StorageFanoutKeysHaveForms` (record) at 65e94ea9 (log rt1-forms-record.full.log). Scaled passed (260.90 s).
3. Control kind-unlisted at 58ade5f9185df9998451299d7f887f30668723c6 on `StorageFanoutKeysHaveForms` (record; log
   rt1-ctl-kind-unlisted.full.log). Must fail at the listing's "matches the forms [] ..." line.
Then: Restore record run, once its scaled run passes. If the Restore fix changes the file, re-make the head and control
commits (each control commit = head + its patch alone) and push them on my ref; copy the file back to the shared tree.
vet/gofmt: clean at the shared tree's current file (both tag sets).
- Update: `StorageFanoutKeysHaveForms` record at 65e94ea9 → `--- PASS: TestMarksVStorageFanoutKeysHaveForms (1027.83s)`,
  exit 0 (job 1687 s wall). Item 2 of "Where to resume" is done.
- Update: `StorageRestore scaled` at 65e94ea9 → exit 1, `--- FAIL: TestMarksVStorageRestore (1770.83s)`:
  `marks_vstorage_live_test.go:520: testwait: TestMarksVStorageRestore: gave up waiting for the message waiting at the
  backup: ses_restore_waiting's mailbox in its context 978018de… to hold [registration copy 1010] 30s before the test
  binary's deadline; last read: []`. So the gone owner's Suspend returned applied, but fan-out never stored the daemon
  message's copy (seq 1010) in the context whose authority names the second owner `gone`. The registration marker had aged
  out by the give-up (CopyTTL, 2.75 min scaled), hence `[]`. vmail1 never reached its own daemon copy to a second owner's
  context (it failed earlier, at :126), so no case has shown such a copy yet. Next: find why the copy is not delivered.
  Compare with a RigOwner context, which gets daemon copies (2b). Check whether the copy waits on the frozen mark of an
  owner whose lane fan-out serves. A fan-out or rig finding goes to Main/MmVmailC; mail to the session before the mark is
  an alternative, but Suspend then waits for that copy to be handled, which needs Rig.Handle.
- Update: control kind-unlisted @58ade5f9 on `StorageFanoutKeysHaveForms` (record) → exit 1:
  `marks_vstorage_live_test.go:132: envoy_fanout's key markcopy.ses_forms_op matches the forms [] of
  topology.FanoutPersistedKinds, want exactly one` (also markcopy.ses_forms_tombstone, _held, _answered) /
  `--- FAIL: TestMarksVStorageFanoutKeysHaveForms (1029.12s)`. Item 3 of "Where to resume" is done; only the Restore case
  (its daemon copy to the second owner's context, then its scaled and record runs) remains.

## Restore investigation (Main's request, after the budget stop)
- Evidence so far: the case gave up at :520 with the mailbox read `[]`. The registration was there earlier (the AwaitItems
  of the registration passed), so by the give-up every item had aged out (2.75 min copy TTL, scaled). The final read
  therefore does not tell "never copied" from "copied beside an item the exact match did not expect".
- Fan-out's copy path does not read a context authority's owner (grep: `.Owner()` appears only in scan/marks_ends.go's
  heads for end (c)). TestMarksVMail2, with the rig owner's mark followed by daemon mail, passes.
- Diagnostic (scratch, never in the tree): af185c73a76af89d0bdf0d7b9c7602f68a046009 = 65e94ea9 + chain + `zz_diag_live_test.go`
  (TestZZDiagSecondOwnerCopy: daemon mail to four sessions: rig owner and `gone`, each unmarked and marked by its own
  owner's Suspend; it logs items, context value, checkpoint and record each time the items change, for 40 s each).
- Diagnostic v1 at af185c73 (`--sh 'cd packages/envoy && go test -tags natslive,markcheck_scaled -p 1 -parallel 1 -count=1
  -v -timeout 10m -run "^TestZZDiagSecondOwnerCopy$" ./internal/fanout/markcheck'`) → `--- PASS (338.04s)`; the daemon
  copy reaches every context: rig owner unmarked `[registration copy 12]`, gone unmarked `[registration copy 17]`, rig
  owner marked `[copy 1017]`, gone marked `[copy 2033]`. So fan-out copies to a second owner's context; the owner is
  not the cause. In both marked rows the owner stand-in's Suspend returned about 2 m 45 s after the mark (record
  MarkedAt 10:21:17.08 → daemon at 10:24:02; 10:24:02.86 → 10:26:48), which is the scaled copy TTL, and by then the
  registration marker had aged out (`[copy …]` with no registration).
- Root cause in my case: `r.AwaitItems(…, MarkerRegistration, CopyOf(mail))` at :520 asks for the registration marker,
  which aged out while Suspend waited, so the exact match could never hold, and later the copy aged out too (`[]`).
- Open question (diagnostic v2 at 888b0a8c logs every lane answer during Suspend): why Suspend returns only once the
  registration marker ages out.
- Diagnostic v2 at 888b0a8c (same command, -timeout 15m) → PASS. For both marked rows (rig owner and `gone`) fan-out
  stored 663 applied answers in all, every one naming the context with `LastBelowP:9 Handled:0` (rig owner) or
  `LastBelowP:15 Handled:0` (gone). Meanwhile the context's mailbox items (all but term markers) were
  `[registration]`, and `[]` once the marker aged out. The stand-in's Suspend asks again after each applied answer with
  a copy unhandled (two a second), and returned only after `2m45.89s` and `2m45.95s`, when an answer let it freeze.
  scan/marks_apply.go's lastBelow doc says "A marker is never the last copy … nothing makes that position reach a
  marker", so LastBelowP > 0 with no mail copy in the mailbox contradicts it. Diagnostic v3 (raw mailbox at the first
  answer) checks what is at those sequences.
- Case fix (in the shared tree's file): the Restore case marks the gone owner's session by one publish from that owner's
  connection (`markAs`, Rig.Mark's form for another owner) and waits for its applied answer, in place of the stand-in's
  Suspend, whose retries wait for the registration marker to age out (above). The exact AwaitItems
  [registration, copy] then holds before the marker's TTL. vet with natslive and natslive,markcheck_scaled rc=0 in the
  worktree; gofmt clean for my file (gofmt -l lists only marks_vcopy_live_test.go, another worker's).
- Head with the fix: b54d36e7daec73e02c3d814acd347591bc965ec5 = 65e94ea9's tree + the fixed file (the chain's control and
  diagnostic commits are its ancestors; its tree holds neither).
- Diagnostic v3 at 13af4b45 (raw mailbox at the first answer): for ses_diag_rig_marked, mailbox seq 8 is the term marker
  (`Envoy-Marker:[term]`, no source headers), and seq 9 is the registration marker (`Envoy-Marker:[registration]
  Envoy-Source-Seq:[20]`, the mark's P 22). Every applied answer names `LastBelowP:9 Handled:0`: **fan-out names the
  registration marker as the context's last copy below P**, against lastBelow's doc in scan/marks_apply.go ("A marker
  is never the last copy … nothing makes that position reach a marker"). An owner that freezes once handled ≥
  last_below_p therefore never freezes a session whose context holds no copy below P, until the marker ages out.
  (Reading the code: lastBelow's mailbox walk counts a registration marker only as `registered`, and noteCopy keeps
  WriteCopy writes alone; I have not found which path yields 9. That is for the owner of marks_apply.go.)
- Cause found: the snapshot my runs used (e7344dba) predates b7b3c1e7 "fix(envoy): the applied answer names a context's
  last mail copy below the mark, never a marker (INFRA-9512)". The old lastBelow took any message whose source is below P,
  the registration marker among them, which diagnostics v2 and v3 show (LastBelowP 9 = the registration marker). Main's
  snapshot e4c1642c carries that fix, my file unchanged, and the fixed remote-case.sh. So this is not a new fan-out finding.
- So I took back the markAs change: the shared tree's file is again exactly the one at 65e94ea9 and at e4c1642c (cmp:
  same). b54d36e7 (the markAs variant on the old base) is superseded; its run is evidence only.
- Restore scaled at e4c1642c9f00b239a822a2a14c981b384ad4a741: started (rt6-restore-scaled-e4c1.full.log).
- b54d36e7 (one-publish mark, old base) Restore scaled → `--- FAIL: TestMarksVStorageRestore (45.83s)`, one error only:
  `marks_vstorage_live_test.go:565: after the restore ses_restore_later's record reads {…} (found false); want its mark
  standing`. Every Verification clause passed in that run: the restore wake on both lanes, both sessions' contexts kept
  past the absence bound, ses_restore_waiting standing with the unhandled-age series past the alert's threshold, ended
  again by the operator, and the series back below the threshold. The failing check, the later mark's record after the
  restore, goes beyond the Verification: the owner's rewrite of its marks at the restore wake is the left-out INFRA-9380
  clause. Fan-out does not apply again the mark source that lies above the restored checkpoint (the later mark's record
  is absent, though its context is kept).
- Case change (shared tree): the post-restore loop checks Kept for both contexts and no longer requires the later mark's
  record (ses_restore_waiting's record is still required standing, in the wait). Commit 80a3db7b2e7575a35b2f883e4371f5110ca06fe2 =
  e4c1642c's tree + this file (parent b54d36e7, so the chain stays reachable), pushed to my ref.
- e4c1642c (Suspend, with fan-out's b7b3c1e7) Restore scaled → `--- FAIL: TestMarksVStorageRestore (45.78s)`, only the
  same :565 line (the later mark's record, removed since). So with the fix the stand-in's Suspend returns at once (the
  whole case took 45.78 s), and every Verification clause passed. Launcher exit 70 after the test (its own step).
- vet of the shared tree's markcheck (natslive; natslive,markcheck_scaled) through podgo.sh: rc=0, no output; gofmt -l
  on my file: empty.
- The two runs at 80a3db7b never ran (exit 70): staging the source bundle took 1686 s on the saturated pod, then
  Kueue's dry run timed out twice and nothing was submitted. Now one job runs Restore scaled then record:
  `"$LEGION_REMOTE_TEST" --ref 80a3db7b2e7575a35b2f883e4371f5110ca06fe2 --class build-nosandbox-spot --mem 8Gi --sh
  'packages/envoy/internal/fanout/markcheck/remote-case.sh StorageRestore scaled; packages/envoy/internal/fanout/markcheck/remote-case.sh StorageRestore'`
  (log rt8-restore.full.log).
- **Restore passes** at 80a3db7b (e4c1642c's tree + my file): scaled `--- PASS: TestMarksVStorageRestore (45.77s)`,
  record `--- PASS: TestMarksVStorageRestore (159.28s)`, one job, exit 0 (log rt8-restore.full.log).

## State (MmVstorageB, end of the Restore investigation)
- All five cases pass scaled and record on the remote route: Repair 11.57/21.01 s, EndsFull 6.91/7.09 s, PagedListing
  6.12/5.61 s, FanoutKeysHaveForms 260.90/1027.83 s (all four at 65e94ea9), Restore 45.77/159.28 s (at 80a3db7b, on
  e4c1642c). The first four were not run again on the newer base; their code is unchanged.
- All six controls fail their lowest test in the pod and their case on the remote route (lines above). Restore and
  EndsFull have no named control.
- The shared tree's `marks_vstorage_live_test.go` is the version at 80a3db7b (vet clean with both tag sets, gofmt clean).
- No fan-out defect to report: the slow Suspend was b7b3c1e7's defect, fixed before e4c1642c. Daemon mail reaches a
  second owner's context (MmVowner told, with a correction about the old base).
- Departure added: Restore does not require the later mark's record after the restore (the owner's rewrite of its marks
  at the restore wake is the left-out INFRA-9380 clause). It requires that mark's context kept, as the Verification says.

## Where to resume
Nothing is running. Main's newest snapshot is bede3ae0. If the caller wants every case's record at one head, run all five
cases from one job at a commit of bede3ae0 + my file (one `--sh` chaining `remote-case.sh Storage<Case> [scaled]`).
