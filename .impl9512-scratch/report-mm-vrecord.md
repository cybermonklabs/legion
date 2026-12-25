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
- `packages/envoy/internal/fanout/scan/marks_absence.go`: (being written) the release read's end-key read.

## Checks
- markcheck vet in the scratch worktree (snapshot + my file): `go -C packages/envoy vet -tags natslive
  ./internal/fanout/markcheck/` rc=0; with `-tags natslive,markcheck_scaled` rc=0. (The shared tree's markcheck did not
  vet at that time for another worker's file: `judgerule.go:33:6: Sample redeclared`.)

## Remote runs
Scratch commit ea5964b7fd631e8e6e61e94e5e9abd3b3dd96a67 = e4c1642c + my case file + the widened remote-case.sh, pushed to
`refs/heads/scratch/INFRA-9512-vrecord`. Scaled runs of all ten tests started together at ~11:25Z, each
`"$LEGION_REMOTE_TEST" --ref ea5964b7fd631e8e6e61e94e5e9abd3b3dd96a67 --class build-nosandbox-spot --mem 8Gi --out
/legion/scratch/tmp/vrecord.tCff/rt1-<case>-scaled.full.log --sh 'packages/envoy/internal/fanout/markcheck/remote-case.sh <case> scaled'`.

## Where to resume
1. Read the ten scaled runs (logs above). Record4 is expected to fail at the late context until the scan fix lands.
2. Scan fix: rows red first (run started), then marks_absence.go, then the control `mm-vrecord-release-gone-entry`,
   then check the eight controls that patch marks_absence.go still apply.
3. Controls of the row (16 exist): prove each against its lowest test in the pod, then its case remotely.
4. INFRA-9901's codec tests by name in both languages.
