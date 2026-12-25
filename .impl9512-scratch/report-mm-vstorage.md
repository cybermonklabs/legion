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
