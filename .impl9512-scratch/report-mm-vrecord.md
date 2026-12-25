# Report: block mm-vrecord (INFRA-9512), worker MmVrecord

Status: in progress (started 2026-12-25 ~10:35Z).
Workspace: `/legion/workspaces/cybermonklabs/legion/infra-9512`. No commit and no jj/git write there.
Scratch worktree: `/legion/scratch/tmp/vrecord.tCff/tree`, at snapshot e4c1642c9f00b239a822a2a14c981b384ad4a741
(`origin/scratch/INFRA-9512-implementer`). Scratch ref for my pushes: `refs/heads/scratch/INFRA-9512-vrecord`.

## Decisions asked and answered
- remote-case.sh's case pattern `^[A-Z][A-Za-z]*[0-9]*[ab]?$` refused names like `Record2Unanswered`. MmVmailC widened
  it to `^[A-Z][A-Za-z]*[0-9]*[A-Za-z]*$` (shared tree; I copy it into my scratch commits).
- (4), late context after its binding's end key is deleted at its keep. Scan drops a prior_ends entry only at the
  record's next write (dropGoneEntries). The absence release (marks_absence.go grantRelease → marks.ReleasedBy) read the
  standing record's prior_ends, so a stale (b) entry released the late context. Main ruled (a): I change fan-out, test
  first, with a control. The absence release counts only the entries whose end key, read at the leader, still names that
  end. A failed read releases nothing. Row first, in the scan test of the absence release. Control
  `mm-vrecord-release-gone-entry`. dropGoneEntries stays as it is.
- The architect added rows: (1) the end key's read fails: nothing released, decided again at the next release read;
  (2) the key names a later end of the same owner: the old entry counts for nothing; (3) after a new identity of
  envoy_session_ends, a key absent there releases nothing; and constraints: the read runs only at an absence decision
  for a context of a binding with an end (b) entry, off the partition's goroutine, and a stalled read stops no copy
  (a row). The read's cost goes in this report.

## Files changed (shared tree)
- `packages/envoy/internal/fanout/markcheck/marks_vrecord_live_test.go` (new): TestMarksVRecord1, TestMarksVRecord2,
  TestMarksVRecord2Unanswered, TestMarksVRecord2UnansweredFifthAndSixth, TestMarksVRecord2Undecodable,
  TestMarksVRecord2FencedAbsent, TestMarksVRecord3, TestMarksVRecord4, TestMarksVRecord4OneBinding, TestMarksVRecord4Core.
  It reuses the package's helpers answerOf, requireNoAnswer, refusedNotOwner, markCopy, requireNoMarkState,
  registerContexts, startOwnerRig, retirementsOf (marks_vowner_live_test.go).
- `packages/envoy/internal/fanout/scan/marks_absence_live_test.go`: startAbsence now puts the owner's end key naming the
  planted record's retained end (b) (putEntryEnd); so does the presence row. startAbsenceWith takes the loop config.
  Five new top-level tests (prefix TestAnAbsenceCheckReadsTheAuthorityBeforeReleasingAMarkedContext): WithItsEndKeyGone,
  WhoseEndKeyReadFails, WhoseEndKeyNamesALaterEnd, UnderANewIdentityOfTheEnds, WhileItsEndKeyReadStalls.
- `packages/envoy/internal/fanout/scan/marks_absence.go`: the release read (readReleased, in its goroutine) reads,
  where the standing record keeps an end (b) entry of the owner and binding the context's decoded authority names,
  that entry's end keys at envoy_session_ends' leader (keyNamedEnds, endKeyStillNames) and posts the record without
  each such entry no key still names; a read that decides nothing posts nothing. grantRelease weighs ReleasedBy over
  that record.
- `packages/envoy/internal/fanout/controls/mm-vrecord-release-gone-entry.patch` (new); `mm-apply-releases-without-end.patch` (re-cut).

## Checks
- markcheck vet in the scratch worktree (snapshot + my file): `go -C packages/envoy vet -tags natslive
  ./internal/fanout/markcheck/` rc=0; with `-tags natslive,markcheck_scaled` rc=0. (The shared tree's markcheck did not
  vet at that time for another worker's file: `judgerule.go:33:6: Sample redeclared`.)

## Remote runs
- Commit ea5964b7fd631e8e6e61e94e5e9abd3b3dd96a67 = e4c1642c + my case file + the widened remote-case.sh. Ten scaled
  launches started together at ~11:00Z; the pod was saturated and each launch staged its source bundle for over 30
  min. Main then capped each worker at two remote runs in flight; I cancelled eight. Of the two kept, Record2 was
  cancelled and Record2Unanswered ran:
  `--- FAIL: TestMarksVRecord2Unanswered (6.92s)` at `marks_vrecord_live_test.go:432: write the head of
  ses_rec_u_raise/… on revision 0: … wrong last sequence: 9: nats: key revision mismatch`. My test's fault: the
  undecoded head's authority of the raise and end (a) sessions equalled their registered context's, so both were one
  context id. Fixed: those heads now name P5 and P6. Log: `/legion/scratch/tmp/vrecord.tCff/rt1-Record2Unanswered-scaled.full.log`.
- Scratch chain now on `refs/heads/scratch/INFRA-9512-vrecord`:
  - 7ef62fd0a3c3c329604d72ebde0e473263039a47 = ea5964b7 + the scan rows (test only) + the (u) authority fix: the rows' red run.
  - 32494ada10ad56499c022c8c82fd9720f9d7ffae = + the marks_absence.go fix.
  - 69718e75ec9eba36cdd86441d43031da26886d37 = + `controls/mm-vrecord-release-gone-entry.patch` and the re-cut
    `controls/mm-apply-releases-without-end.patch`.
  - Vet at 32494ada in the worktree: `go -C packages/envoy vet -tags natslive ./internal/fanout/scan/ ./internal/fanout/markcheck/` rc=0.

## Scan fix: rows red first
- Pod, shared tree, before the fix (rows only):
  `go -C packages/envoy test -tags natslive -p 2 -parallel 1 -count=1 -timeout 900s -v -run '^TestAnAbsenceCheckReadsTheAuthorityBeforeReleasingAMarkedContext(WithItsEndKeyGone|WhoseEndKeyReadFails|WhoseEndKeyNamesALaterEnd|UnderANewIdentityOfTheEnds|WhileItsEndKeyReadStalls)$' ./internal/fanout/scan/`
  → `marks_absence_live_test.go:461: a late context of the binding whose end key went: the owner requested
  map[cfbb4154…:[4 4 4 4]] past three bounds, want every context held` / `--- FAIL: …WithItsEndKeyGone (67.36s)`.
  The run then hit the tool's 1500 s limit in the saturated pod before the other four rows printed; their red runs
  go to the remote route at 7ef62fd0.
- Control re-cut: `mm-apply-releases-without-end.patch` no longer applied (its context line `marks.ReleasedBy(standing.Record, …)`
  became `marks.ReleasedBy(c.released.record, …)`). Header and change unchanged; hunk context and line updated.
  The other seven controls that patch marks_absence.go (`mm-apply-absence-retry-unchecked`, `-endb-retry-checked`,
  `-oldest-not-read`, `-skips-release-read`, `mm-vmail-wake-once`, `pending-absence-retires`, `retirement-not-kept`)
  pass `git apply --check` on the fix (worktree at 32494ada).

## The read's cost (for the handoff note)
- When: only at a release read (protocol WriteReadReleased), which the core asks for once per held context past its
  absence bound and again each re-wake interval, and only where the standing record keeps an end (b) entry of the
  owner and binding that the context's decoded authority names (withEntry keeps at most one per owner, binding and
  case). No read for a void or unanswered authority, nor for a record with no such entry.
- How many: one leader read of the owner's end key (`end.<owner>.<sid>`); a second, of the operator's key
  (`.op`), only where the owner's does not name the entry. Each is store.Marks.ReadEndKey: a LastBySubject at
  envoy_session_ends' leader, plus a filtered STREAM.INFO where it answers no message.
- Where: in the release read's goroutine (p.runs.Go), after the authority read, so the partition's loop never waits on
  it; a stalled read stops no copy (row WhileItsEndKeyReadStalls).

## Controls: lowest tests in the pod (marks core)
Script `/legion/scratch/tmp/vrecord.tCff/ctl-marks.sh`, in the scratch worktree at 69718e75: for each patch
`git apply --check`, `git apply`, `go -C packages/envoy test -parallel 1 -count=1 -run '^<test>$' ./internal/fanout/marks/`,
`git apply -R`; `git status` clean after (only the untracked scratch script). Each failed its test:
- mm-vrecord-union → `--- FAIL: TestVisibilityTable`, `visibility_test.go:39: differing lists:` and `a list beside an empty one:`
- mm-vrecord-first-64 → `--- FAIL: TestVisibilityTable`, `visibility_test.go:39: 65 keys:`
- mm-vrecord-empty-unknown → `--- FAIL: TestVisibilityTable`, `visibility_test.go:39: an empty shared list:`
- mm-vrecord-dropped-replay-retires → `--- FAIL: TestANinthPriorEndDropsTheOldest`, `end_test.go:346: the dropped end's replay:`
- mm-vrecord-drop-early → `--- FAIL: TestANinthPriorEndDropsTheOldest`, `end_test.go:340: a ninth entry: prior_ends = …` (7 entries), `:352`, `:354`
- mm-vrecord-mark-waits → `--- FAIL: TestANinthPriorEndDropsTheOldest`, `end_test.go:338: a mark over an ended record of 8 entries = marks.NoAnswer{}, want a Retake that waits for no entry`
- mm-vrecord-release-dropped-binding → `--- FAIL: TestReleasedByTable`, `release_test.go:52: a lower generation whose entry was dropped: ReleasedBy = 2026-12-24 10:01:00 +0000 UTC, true; want …, false` (and five more rows)
- mm-vrecord-older-binding-takes → `--- FAIL: TestApplyMarkTable`, `mark_test.go:218: ApplyMark:` (four rows)
All 17 mm-vrecord-*.patch and the re-cut mm-apply-releases-without-end pass `git apply --check` on the shared tree and
on the scratch commit.

## Where to resume
1. Two remote jobs to start (at most two in flight): the rows' red run at 7ef62fd0 (+ Record4 scaled, expected to
   fail at the late context), and at 69718e75 the scan absence tests, the codec tests and all ten cases scaled.
2. Controls (16 exist + the new one + the re-cut): one chained remote job at 69718e75 that applies each patch in the
   job's tree, runs its lowest test and its case's record run, and reverses it. Marks-core lowest tests in the pod.
3. Record runs of all ten cases (one chained job).
4. INFRA-9901's codec tests by name in both languages.
