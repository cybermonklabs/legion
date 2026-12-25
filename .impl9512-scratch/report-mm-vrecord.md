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

## Codec clauses (INFRA-9901's tests, recorded here)
- TypeScript, pod, shared tree: `(cd packages/contracts && bun test src/envoy-native-marks.test.ts -t 'TestEveryMarkVectorRoundTrips|TestMarkRecordMaxBytesIsTheLargestVector|TestARecordWithNoVisibilityReadsUnknown|TestAnOwnerFormWakeNamesOnlyTheSessionAndTime')`
  → `430 pass`, `0 fail`, `995 expect() calls`, `Ran 430 tests across 1 file. [911.00ms]` (bun v1.4.4).
- Go: `go test -tags natslive -count=1 -v -run '^(TestEveryMarkVectorRoundTrips|TestMarkRecordMaxBytesIsTheLargestVector|TestARecordWithNoVisibilityReadsUnknown|TestAnOwnerFormWakeNamesOnlyTheSessionAndTime)$' ./listenerwire/native/`
  runs in the remote green job at 69718e75 (the pod was saturated).

## Remote results so far (read at ~12:35Z; both jobs still running when I stopped)
- Red job at 7ef62fd0 (rows, no fix), log `/legion/scratch/tmp/vrecord.tCff/rt2-red.full.log`. All four rows I could read fail, as they must:
  - `--- FAIL: …WithItsEndKeyGone (11.92s)`: `marks_absence_live_test.go:463: a late context of the binding whose end key went: the owner requested map[cfbb4154…:[4 4 …]] past three bounds, want every context held`
  - `--- FAIL: …WhoseEndKeyReadFails (6.35s)`: `:478: while the end key's read fails: the owner requested map[b746a568…:[4 …]] past three bounds, want every context held`
  - `--- FAIL: …UnderANewIdentityOfTheEnds (8.04s)`: `:533: a context of the binding whose end key the new identity of envoy_session_ends lacks: the owner requested map[15c6173d…:[4 …]] …`
  - `--- FAIL: …WhileItsEndKeyReadStalls (6.09s)`: `:551: the absence check sent no read of ses_key_stalls_0's end key in three bounds`
  - WhoseEndKeyNamesALaterEnd's line was not in my last read. Record4 scaled was to follow in the same job.
- Green job at 69718e75 (with the fix), log `/legion/scratch/tmp/vrecord.tCff/rt2-green.full.log`. So far:
  - `--- PASS: …UnderANewIdentityOfTheEnds (9.96s)`.
  - `--- FAIL: …WhileItsEndKeyReadStalls (6.92s)`: `:551: the absence check sent no read of ses_key_stalls_0's end key in three bounds`.
    Not yet diagnosed. Likely cause: the row's proxy filter does not match the end-key read's request. The filter
    holds `$JS.API.STREAM.MSG.GET.KV_envoy_session_ends` with `"last_by_subj":"$KV.envoy_session_ends.end.<owner>.<sid>`.
    But `store.Marks.ReadEndKey` goes through `store.ReadLast`, whose request subject and body I did not check. If
    that is the cause, WhoseEndKeyReadFails (same filter, through RefuseRequests) could also pass for the wrong
    reason. Check ReadLast's request first, then fix endKeyRead in marks_absence_live_test.go.
  - The other rows, the existing absence tests, the Go codec tests and the ten cases scaled had not printed yet.
- Red job at 7ef62fd0 ended (exit 1, 1888 s). Its own lines, and a correction of my earlier mixed read of both logs:
  - Red as wanted: `--- FAIL: …WithItsEndKeyGone (11.92s)` (`:463`), `…UnderANewIdentityOfTheEnds (8.04s)` (`:533`),
    `…WhileItsEndKeyReadStalls (6.09s)` (`:551`, no end-key read before the fix).
  - `--- FAIL: …WhoseEndKeyNamesALaterEnd (1744.60s)`: the row waited 29 min, unbounded, for "fan-out's answer to the
    later end on the same key", and that answer never came. This is a defect in the row: it waits with no bound, and
    it assumes the later end (a) of binding 1 beside binding 2's standing mark gets a second answer on that key's
    lane. Its give-up took the rest of the binary's time, so `…WhoseEndKeyReadFails` failed only as collateral
    (3.14s, "gave up waiting for the replica's first pinned connection").
  - So the `:478` line (`while the end key's read fails: the owner requested … want every context held`,
    WhoseEndKeyReadFails, 6.35s) came from the GREEN log at 69718e75, beside the green stall failure. Both point to
    the same row defect: the rows' proxy filter on the end-key read (`endKeyRead`) does not match the request that
    `store.ReadLast` sends, so the read is neither refused nor held. The fix's own row UnderANewIdentityOfTheEnds is red
    without the fix and green with it.
  - `--- FAIL: TestMarksVRecord4 (8.13s)` at `marks_vrecord_live_test.go:733: beside the third binding's mark the record
    keeps [{Owner:theorem-session BindingGeneration:2 Case:b N:2 …}], want each earlier end (b), of bindings 1 and 2`.
    Binding 1's entry (from the owner's end key) was gone once binding 3's mark retook the record. The owner key
    should still name that end: the operator's end of binding 2 went on the `.op` key. Not diagnosed. Check whether
    the owner stand-in puts its end key again, and what dropGoneEntries read for binding 1's entry at the operator's
    end write or at the retake.
- Green job at 69718e75 ended (exit 1, 6139 s; log `/legion/scratch/tmp/vrecord.tCff/rt2-green.full.log`):
  - Scaled PASS: `--- PASS: TestMarksVRecord1 (6.68s)`, `TestMarksVRecord2 (7.48s)`, `TestMarksVRecord3 (6.95s)`,
    `TestMarksVRecord4OneBinding (7.94s)`, `TestMarksVRecord4Core (0.00s)`.
  - Go codec tests PASS: `TestEveryMarkVectorRoundTrips (0.04s)` with every subtest,
    `TestMarkRecordMaxBytesIsTheLargestVector (0.01s)`, `TestARecordWithNoVisibilityReadsUnknown (0.01s)`,
    `TestAnOwnerFormWakeNamesOnlyTheSessionAndTime (0.01s)`; `ok …/listenerwire/native 0.053s`.
  - Scan: `…UnderANewIdentityOfTheEnds` PASS (9.96s). `…WhileItsEndKeyReadStalls` FAIL (`:551`, no read) and
    `…WhoseEndKeyReadFails` FAIL (`:478`, released) point to the endKeyRead filter defect. `…WhoseEndKeyNamesALaterEnd`
    hung 2347 s at `:498` ("last read: 1": only one answer on that key). Its give-up made every later scan test fail
    as collateral ("gave up waiting for the replica's first pinned connection"), the existing absence tests among
    them. So the existing rows with the planted end key have no valid run yet.
  - `TestMarksVRecord2Unanswered` FAIL (15.74s): `:447: the higher N while the read is held: fan-out did not answer the
    mark … of ses_rec_u_raise within 8s`. Not diagnosed. Either the raise waits on the held read (against
    TestTheOwnerCheckReadsEachContextsAuthorityExceptForAHigherN, which uses Undecodable rather than Unanswered), or
    the bound is too short on the rig.
  - `TestMarksVRecord2UnansweredFifthAndSixth` FAIL (17.49s): `:542`. The older binding's end (b) over the newer
    binding's taken record was answered at once, `Ended` (b, N 1), while the read was held. `:556` wanted stale after
    the release. So fan-out answers that end at once, ended (b): through besideTake, since the session's snapshot also
    holds the newer binding's decoded context. The Verification wants no answer while held, then stale. Either my
    setup differs from the Verification's fifth session (no decoded context of the older binding, which mine meets), or
    this is a fan-out finding: besideTake answers ended before the Unanswered head's read. Ask Main before changing.
  - `TestMarksVRecord2Undecodable` and `TestMarksVRecord2FencedAbsent` FAIL (each ~1771 s, unbounded): `:607`. The
    standing mark of the raise session (vrMarkAll, before any undecoded head) got no answer. A first mark with one
    registered context answered nothing, for both. Not diagnosed. vrMarkAll's wait is unbounded (answerOf); bound it.
  - `TestMarksVRecord4` FAIL (7.94s): `:733`, binding 1's entry gone beside binding 3's mark, as at 7ef62fd0.

- INFRA-9901 round 1 is in the shared tree's history: MarkSource and MarkRecord Host/Title become *string. My case file
  uses them as strings: `vrMark` sets `Host: host, Title: title`, and TestMarksVRecord3 compares `rec.Host` and
  `rec.Title`. My scan change also builds on the old API. Main: keep remote commits on snapshot 31bcd028 until the
  tree compiles again; MmRecords9901 adapts the shared tree's files.

## Round 2 (after the budget stop; Main asked for items 1 to 5)
- Fifth session: sent to Main with V17's words, my setup, fan-out's answer and the log line. Architect ruled (a), V17
  stands. I made it, test first:
  - `marks/end_test.go`: TestAnOlderBindingsEndBAppliesBesideATake split. Its decoded-context rows stay as they were
    (ended (b) at once); new TestAnOlderBindingsEndBAppliesBesideATakeWaitingOnAnUnansweredHead (entry written, no
    answer, held; then ended (b) with the retirement once the read names its binding, stale once it names another)
    and TestAnOlderBindingsEndBAppliesBesideATakeWithNoContextOfItsBinding (entry written, stale at once).
  - `marks/end.go`: atStanding sends an older binding's end (b) beside a take, first application or entry replay, to
    besideAnswer: ended (b) where owed() finds a decoded context of its binding within the snapshot, no answer with the
    unanswered contexts held where only those stand, stale where neither. besideTake still writes its entry at once;
    its Answered replay retires nothing. MmRules20 confirmed it is not editing marks/end.go or end_test.go.
  - Control `controls/mm-vrecord-beside-take-answers-while-held.patch` (new): answers stale while held. It must fail
    the new row, then TestMarksVRecord2UnansweredFifthAndSixth. It applies on the shared tree and the scratch commit.
- Scan rows' defects fixed: the mark stores read through the pinned connection, whose proxy startVia never handed
  out. marks_rig_live_test.go now has startPinnedVia (startVia calls it), absenceWorld keeps `pinned`, and the
  read-fails and stall rows hold or refuse the end-key read there. Every row wait is bounded (holdsWithin,
  advanceWithin, registeredWithin). The later-end row advances the owner's fake clock while it waits for the second
  answer (fan-out's end step runs on that clock), at most 120 one-minute steps.
- TestMarksVRecord4's lost entry explained: marks/records.go supersedes() treats an end (a) or (b) of an owner as
  replacing that owner's earlier end of the same case, "whose end key it was written over", whichever key it came
  on. So the operator's end (b) of binding 2 dropped binding 1's entry. The case now puts both ends on the owner's
  key, as V17's sequence reads: the second end names a later end on the first one's key. The late context is of
  binding 2, whose end key is deleted at its keep. Its waits are bounded (end key: EndKeyKeep + 2 min).
- Every wait in my case file is bounded (vrWithin, vrRegister, vrApplied with diagnostics, 45 s for setup). The
  raise and the end answers in (u) get vrReadWait + vrDecodeWait, past the held read's own wait. The same-N retry
  keeps vrDecodeWait, as V17's control requires. fanouttest.UndecodedAuthorityHead's own internal waits are
  testwait.Until (not my file).
- New scratch base: worktree `/legion/scratch/tmp/vrecord.tCff/tree2` on snapshot 31bcd028 (old API; my case file's
  three Host/Title spots reverted there). The earlier chain is kept on `refs/heads/scratch/INFRA-9512-vrecord-1`
  (tip 1f8c148d).
  - b0571e21c17ce0823d90cb0f457a65d0667d3e1c = 31bcd028 + tests (case file, scan rows, marks rows), controls, vrecord-controls.sh.
  - 1f691aebaed5de96c07bc6f926f041e7f9d9e4b4 = + marks/end.go fix (`refs/heads/scratch/INFRA-9512-vrecord`).
- Remote jobs started at 1f691aeb: main (`rt3-green.full.log`: vet with both tag sets, marks tests, scan absence
  tests, ten cases scaled) and controls (`rt3-controls.full.log`: ./vrecord-controls.sh, 19 controls).
- Main job at 1f691aeb (`rt3-green.full.log`, ended exit 0 at its last case):
  - `vet: clean`, with natslive and natslive,markcheck_scaled.
  - marks: `--- PASS:` TestAnOlderBindingsEndBAppliesBesideATake, …WithNoContextOfItsBinding,
    …WaitingOnAnUnansweredHead, TestANinthPriorEndDropsTheOldest, TestAReplayRetiresOnlyTheSnapshot and
    FuzzApplyEndIsIdempotent (seeds); `ok …/marks 0.018s` for the whole package.
  - scan: `--- PASS:` …UnderANewIdentityOfTheEnds (9.44s), …WhileItsEndKeyReadStalls (4.96s), …WhoseEndKeyReadFails
    (12.89s), …WithItsEndKeyGone (8.16s), TestAnAbsenceCheckReadsTheAuthorityBeforeReleasingAMarkedContext (all rows) and
    TestARefusedAbsenceRetirementIsCheckedAgainBeforeItsRetry. `--- FAIL: …WhoseEndKeyNamesALaterEnd (21.91s)`, at
    `:526: fan-out's answer to the later end on the same key: it did not hold within 120 steps`. The row counted two
    answers on the key, and only one came. It now waits for the later end (a)'s own answer and names the key's
    answers if none comes.
  - Scaled PASS: TestMarksVRecord1 (6.59s), TestMarksVRecord2 (7.56s), TestMarksVRecord2UnansweredFifthAndSixth (14.71s,
    the fifth session now held, then stale), TestMarksVRecord3 (7.28s), TestMarksVRecord4OneBinding (8.14s),
    TestMarksVRecord4Core (0.00s), TestMarksVRecord4 (323.02s; beside the third binding's mark the record kept binding 2's (b)).
  - Scaled FAIL, each a defect of my test, now fixed:
    - TestMarksVRecord2Unanswered `:481`: no answer to the raise within 20 s.
    - TestMarksVRecord2Undecodable and …FencedAbsent `:641`: the setup mark's record was written
      (`… N:1 PublicationID:6b8a2a53… Version:1 …`), but the lane held no answer.
    - Cause: past INFRA-8633's batch bound, fan-out settles an in-flight mark with no answer, and the owner's retry
      decides it (scan BatchBoundReached; R6/I5). The rig's authority pass adds sources every half second, so a mark
      whose put waits (behind a held read, or slow) can cross the bound.
    - Fix: setup marks now retry the same N every 10 s, as fanouttest.Owner does (vrMarkApplied), and so does (u)'s
      retry after the release. The raise is checked by its record: raised to N 2 with visibility unknown, and refused
      by no answer. Then comes V17's named owner retry of that N, answered within 8 s with the record kept.
- Controls job at 1f691aeb (`rt3-controls.full.log`, running), in the accepted form:
  - mm-vrecord-clock: `--- FAIL: TestMarkedAtIsTheSourceTimestamp` (`marks_step_live_test.go:93`), then `--- FAIL: TestMarksVRecord1` (`:346`).
  - mm-vrecord-rewrite: `--- FAIL: TestMarkedAtIsTheSourceTimestamp` (`:99`), then `--- FAIL: TestMarksVRecord1` (`:351`).
  - mm-vrecord-union: `--- FAIL: TestMarksVRecord2` (`:407: two different lists: the record's visibility is {Known:true Projects:[INFRA P2]}, want unknown`).
  - mm-vrecord-first-64: `--- FAIL: TestMarksVRecord2` (`:407: 65 project keys: … Known:true Projects:[P01 … P64]`).
  - mm-vrecord-empty-unknown: `--- FAIL: TestMarksVRecord2` (`:407: a shared empty list: the record's visibility is &{Known:false Projects:[]}, want the list []`).
  - mm-vrecord-decode-by-revision: `--- FAIL: TestTheOwnerCheckReadsEachContextsAuthorityFromAnEarlierRevision`, then `--- FAIL: TestMarksVRecord2 (50.63s)`.
  - mm-vrecord-apply-without-decode and -answers-unanswered: `--- FAIL: TestTheOwnerCheckReadsEachContextsAuthorityOnceAPartReadAnswers`.
    Their case runs on TestMarksVRecord2Unanswered count for nothing at 1f691aeb, since that case failed there
    unpatched. They run again at 782e55e0.
- Next commit: 782e55e06585e7483341952fca705ffbdfd19968 = 1f691aeb + the owner retries and the later-end row. Its job
  (`rt4.full.log`): vet, the marks rows red with b0571e21's end.go and then green, the later-end row, the three fixed
  cases scaled, then the record runs of all ten.


## Control form (Main accepted)
Each control runs on the remote route by applying its patch inside one job at my pushed head. The job's log must show,
per control: the `git apply` of the named patch, `git diff --stat` after it, the lowest test's and the case's own
`--- FAIL:` lines, then `git apply -R`. `vrecord-controls.sh` in the worktree now prints all of these. It is
uncommitted: the pushed 1f8c148d holds the earlier version without `git diff --stat`, so commit and push the new one
first. Main also confirmed that TestMarksVRecord4's 25-minute record run is fine (markcheck cases are no Bazel
tests). Keep its scaled run short.

## Where to resume
1. Both remote jobs die with my session. Start them again (at most two in flight), and read each `--- PASS/FAIL` line:
   - Green, at a new commit once item 2 is done (the command at 69718e75 was):
     `"$LEGION_REMOTE_TEST" --ref <sha> --class build-nosandbox-spot --mem 8Gi --out /legion/scratch/tmp/vrecord.tCff/rt3-green.full.log --sh 'cd packages/envoy && go test -tags natslive -p 1 -parallel 1 -count=1 -v -timeout 40m -run "^(TestAnAbsenceCheckReadsTheAuthorityBeforeReleasingAMarkedContext.*|TestARefusedAbsenceRetirementIsCheckedAgainBeforeItsRetry)$" ./internal/fanout/scan/; go test -tags natslive -count=1 -v -run "^(TestEveryMarkVectorRoundTrips|TestMarkRecordMaxBytesIsTheLargestVector|TestARecordWithNoVisibilityReadsUnknown|TestAnOwnerFormWakeNamesOnlyTheSessionAndTime)$" ./listenerwire/native/; for c in Record1 Record2 Record2Unanswered Record2UnansweredFifthAndSixth Record2Undecodable Record2FencedAbsent Record3 Record4OneBinding Record4Core Record4; do echo "remote-case: $c scaled"; internal/fanout/markcheck/remote-case.sh $c scaled; done'`
   - Red evidence still missing: WhoseEndKeyNamesALaterEnd, and Record4 scaled without the fix. Run the five rows plus
     `internal/fanout/markcheck/remote-case.sh Record4 scaled` at 7ef62fd0a3c3c329604d72ebde0e473263039a47.
2. Diagnose `…WhileItsEndKeyReadStalls` (above). Main's newest snapshot is 31bcd028e4bdec7a3e73d8e57e085cdb6382bac8:
   rebase the scratch work onto it with my files copied in (the case file, the scan test file, marks_absence.go, the
   two control files, vrecord-controls.sh). Vet scan and markcheck once, then push to `refs/heads/scratch/INFRA-9512-vrecord`.
   The worktree is `/legion/scratch/tmp/vrecord.tCff/tree`, and its tip 1f8c148d64920f6a582ad3724a7af51ccaa59777 is pushed.
3. Controls job: `"$LEGION_REMOTE_TEST" --ref <tip> --class build-nosandbox-spot --mem 8Gi --out /legion/scratch/tmp/vrecord.tCff/rt-controls.full.log --sh './vrecord-controls.sh'`.
   The script is a scratch-only file at the repo root of that commit. For each of the 17 mm-vrecord-* controls and the
   re-cut mm-apply-releases-without-end, it applies the patch in the job's tree and runs the control's lowest scan
   test, where that is a scan test. It then runs the case's record run and reverses the patch. Each case run must print
   its own `--- FAIL:`. Departure to report: every control runs at one pushed commit that holds all the patches, each
   applied in the job's tree, not at one control commit per patch. The reason is the pod's limit on launches.
4. Record runs of the ten cases at the final commit: one chained job, `remote-case.sh <case>` without `scaled`.
5. Measured times: none yet from a passing remote run. Record each case's scaled and record time, and each scan row's
   time. The pod's red run of WithItsEndKeyGone took 67 s in a saturated pod; on the remote route the rows took 6-12 s.
6. Gazelle (caller): scan's test file now imports `internal/id` and `slices`.
7. Not done: none of the ten cases has passed a remote run yet. TestMarksVRecord4's record run waits EndKeyKeep
   (15 min) plus up to five absence bounds (2 min each), about 25 min. That is over the 25 s test rule: a departure to
   report, since the Verification states these as real-time waits.
