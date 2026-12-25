# Report: the applied answer names only mail copies as a context's last copy below P (INFRA-9512, worker LastBelowB)

Status: done in the shared tree, nothing committed. Fix in, six answer rows green, one new control and five re-cut controls proved and reversed, every control on `marks_apply.go` applies, vet and gofmt clean. MmVmailC told; it answered that its case (1) needs no change for this fix: the case checks positions only for `ses_project` and `ses_no_project`, and needs only an applied answer for the never-resumed session.

## Files changed
- `packages/envoy/internal/fanout/scan/marks_apply.go`:
  - `lastBelow` now returns `(last uint64, registered bool, err error)`: `last` is the mailbox sequence of the last **mail copy** whose source is below P, 0 for none; a marker is never it. `registered` is whether the mailbox shows the context registered below P: such a copy, or its registration marker (stored at the registration's own source). The partition's own copies (`ownCopyBelow`, WriteCopy only) answer `(seq, true)`; the newest message is taken only where it is a mail copy below P; otherwise the walk keeps the last mail copy below P and notes a registration marker below P.
  - `below` now returns `(marker string, ok bool)`: whether the message names a source below P, and its `Envoy-Marker` kind ("" for a mail copy).
  - `answerApplied`: the registration judgement for a context registered since the decision is `if !registered && !decided[k] { continue }` (was `last == 0`), so a context registered below P with no copy below P is named with `LastBelowP` 0, and one registered above P is still left out.
  - Doc comments of `answerApplied`, `lastBelow`, `below`, and the inline why-comment on the judgement.
- `packages/envoy/internal/fanout/scan/marks_apply_live_test.go`: three new rows in `TestApplyMarkAnswersEachContextsPositions`, the test's doc comment, imports `bus` and `contracts`.
- `packages/envoy/internal/fanout/controls/mm-apply-answer-names-marker.patch` (new).
- Re-cut (header and break kept, diff re-made on the new lines): `mm-apply-answer-above-p.patch`, `mm-apply-answer-decision-candidates.patch`, `mm-vmail-position-ahead.patch`, `mm-service-answer-newest-copy.patch`, `mm-vmail-zero-after-takeover.patch`.

## Rows (marks_apply_live_test.go, TestApplyMarkAnswersEachContextsPositions)
- `a context whose only message below P is its registration marker`: ctxN(1) registered, its marker seen, the mark; the answer names it with `LastBelowP` 0.
- `a registration below P held when the mark is decided, with no copy below P`: as the existing held row but with no mail: ctxN(1) open (marker only), ctxN(2) registered following alpha while `NoMessageForKey` holds the session; the mark; no answer for 1 s; release; the answer names both with `LastBelowP` 0; ctxN(2)'s registration marker is stored.
- `a context whose mail below P is withheld behind a gap marker` (Main's row from the architect, Dispatch comment 9d21e79d replying to 4597cbff: "A gap marker is read on wake, as R4 requires."): ctxN(2) (scope INFRA + P2; the authority writer never reads P2, so P2 is stale) registered following `notifications.github.acme.widget.>`; a GitHub event of acme/widget is withheld from it with a `repository_withheld` gap marker (no copy); the mark; the answer names it with `LastBelowP` 0 and `Handled` 0; after the answer the gap marker is still in the mailbox at its sequence.

### Red on the code before the fix
Command: `go -C packages/envoy test -tags natslive -p 2 -parallel 1 -count=1 -v -run '^TestApplyMarkAnswersEachContextsPositions$/^(a_context_whose_only_message_below_P_is_its_registration_marker|a_registration_below_P_held_when_the_mark_is_decided,_with_no_copy_below_P|a_context_whose_mail_below_P_is_withheld_behind_a_gap_marker)$' ./internal/fanout/scan/`
- `marks_apply_live_test.go:127: with 5039403f…'s registration marker its one message below P, the mark at 8 is answered … Contexts:[{Context:5039403f… LastBelowP:3 Handled:0}]}), want applied at 8 with [{… LastBelowP:0 …}]`
- `marks_apply_live_test.go:182: with markers alone below P in 5ac85a90…'s mailbox, the mark at 9 is answered … Contexts:[{Context:5ac85a90… LastBelowP:3 Handled:0}]}), want … LastBelowP:0`
- `marks_apply_live_test.go:149: once the hold drained the mark at 11 is answered … Contexts:[{Context:05ffccdf… LastBelowP:5 Handled:0} {Context:a0dd2d35… LastBelowP:3 Handled:0}]}), want … each LastBelowP:0`
- `--- FAIL: …/a_context_whose_only_message_below_P_is_its_registration_marker (7.62s)`, `--- FAIL: …/a_context_whose_mail_below_P_is_withheld_behind_a_gap_marker (7.97s)`, `--- FAIL: …/a_registration_below_P_held_when_the_mark_is_decided,_with_no_copy_below_P (12.07s)`; `FAIL github.com/sjawhar/envoy/internal/fanout/scan 27.851s`

### Green on the fix (all six rows)
Command: `go -C packages/envoy test -tags natslive -p 2 -parallel 1 -count=1 -v -run '^TestApplyMarkAnswersEachContextsPositions$' ./internal/fanout/scan/`
```
--- PASS: TestApplyMarkAnswersEachContextsPositions (0.00s)
    --- PASS: TestApplyMarkAnswersEachContextsPositions/copies_waiting_in_each_context (20.71s)
    --- PASS: TestApplyMarkAnswersEachContextsPositions/a_context_whose_only_message_below_P_is_its_registration_marker (25.09s)
    --- PASS: TestApplyMarkAnswersEachContextsPositions/a_context_whose_mail_below_P_is_withheld_behind_a_gap_marker (24.64s)
    --- PASS: TestApplyMarkAnswersEachContextsPositions/a_registration_below_P_held_when_the_mark_is_decided,_with_no_copy_below_P (33.52s)
    --- PASS: TestApplyMarkAnswersEachContextsPositions/a_registration_above_P_stored_before_the_answer_goes (17.36s)
    --- PASS: TestApplyMarkAnswersEachContextsPositions/a_registration_below_P_held_when_the_mark_is_decided (24.68s)
ok  	github.com/sjawhar/envoy/internal/fanout/scan	146.384s
```
(The pod was loaded during this run: the same rows took 7.6 s, 8.0 s and 12.1 s in the red run, and the old rows 5-10 s in ApplyFix's report.)

### Other answer tests by name, on the fix (all pass)
Command: `go -C packages/envoy test -tags natslive -p 2 -parallel 1 -count=1 -v -run '^(TestTheAnswerNeverRunsAheadOfTheHandledPosition|TestAMarkDecidedWhileItsSessionsPutIsInFlightIsAnsweredOnceItSettles|TestTheAnswerNamesTheLastCopyAfterATakeover|TestTheAnswerWaitsForTheHeldWritesBelowTheMark)$' ./internal/fanout/scan/`
```
--- PASS: TestTheAnswerWaitsForTheHeldWritesBelowTheMark (22.91s)
--- PASS: TestTheAnswerNeverRunsAheadOfTheHandledPosition (25.52s)
--- PASS: TestTheAnswerNamesTheLastCopyAfterATakeover (38.80s)
    --- PASS: TestTheAnswerNamesTheLastCopyAfterATakeover/a_takeover (25.27s)
    --- PASS: TestTheAnswerNamesTheLastCopyAfterATakeover/a_restart's_replay_at_P,_part_(2)_bound_as_the_service_binds_it (13.53s)
--- PASS: TestAMarkDecidedWhileItsSessionsPutIsInFlightIsAnsweredOnceItSettles (0.00s)
    --- PASS: …/an_owner's_retry_while_the_create's_put_is_held (11.79s)
    --- PASS: …/a_takeover's_replay_of_a_kept_ended_record's_mark_and_the_deposed_retake (16.85s)
ok  	github.com/sjawhar/envoy/internal/fanout/scan	116.063s
```
(Under the same pod load; ApplyFix measured these at 5.8-11 s.)

## Controls
- `git apply --check` of every control that patches `marks_apply.go` (31 with the new one): all apply. Five needed a re-cut because the edit changed their lines: `mm-apply-answer-above-p`, `mm-apply-answer-decision-candidates`, `mm-vmail-position-ahead`, `mm-service-answer-newest-copy`, `mm-vmail-zero-after-takeover` (the last did not apply at all after the edit). The others apply with offsets that predate this edit (their hunks lie above line 755, which the edit does not move).
- Each control below was proved in the shared tree: `git apply`, its run, `git apply -R` (exit 0).
- `mm-apply-answer-names-marker` (new; `below` returns "" as the marker kind, so the registration marker counts as a copy again). Run: the three new rows (`-run '^TestApplyMarkAnswersEachContextsPositions$/^(a_context_whose_only_message_below_P_is_its_registration_marker|a_registration_below_P_held_when_the_mark_is_decided,_with_no_copy_below_P|a_context_whose_mail_below_P_is_withheld_behind_a_gap_marker)$'`). Failing lines:
  - `marks_apply_live_test.go:127: with 5039403f…'s registration marker its one message below P, the mark at 8 is answered … (applied &{P:8 Contexts:[{Context:5039403f… LastBelowP:3 Handled:0}]}), want applied at 8 with [{Context:5039403f… LastBelowP:0 Handled:0}]`
  - `marks_apply_live_test.go:182: with markers alone below P in 5ac85a90…'s mailbox, the mark at 9 is answered … LastBelowP:3 …, want … LastBelowP:0`
  - `marks_apply_live_test.go:149: once the hold drained the mark at 11 is answered … [{Context:05ffccdf… LastBelowP:5 Handled:0} {Context:a0dd2d35… LastBelowP:3 Handled:0}] …, want … no copy below it`
  - `--- FAIL: …/a_context_whose_only_message_below_P_is_its_registration_marker (23.01s)`, `--- FAIL: …/a_context_whose_mail_below_P_is_withheld_behind_a_gap_marker (28.62s)`, `--- FAIL: …/a_registration_below_P_held_when_the_mark_is_decided,_with_no_copy_below_P (38.48s)`; `FAIL … scan 90.789s`; revert exit 0.
- `mm-apply-answer-above-p` (re-cut: drops the judgement `if !registered && !decided[k]` and its comment; `registered` is blanked so it compiles). Header command row `a_registration_above_P_stored_before_the_answer_goes`: `marks_apply_live_test.go:112: with 969a8d01… registered above P, the mark at 9 is answered … Contexts:[{Context:3c56c352… LastBelowP:4 Handled:0} {Context:969a8d01… LastBelowP:0 …}] …, want … alone`; `--- FAIL: …/a_registration_above_P_stored_before_the_answer_goes (17.09s)`; `FAIL … scan 17.727s`; revert exit 0.
- `mm-apply-answer-decision-candidates` (re-cut: context line `last, registered, err := l.lastBelow(…)`; same two removed blocks). Header command row `a_registration_below_P_held_when_the_mark_is_decided`: `marks_apply_live_test.go:87: once the hold drained the mark at 13 is answered … Contexts:[{Context:08f702e5… LastBelowP:6 Handled:0}]}), want applied at 13 with each context registered below it [{Context:08f702e5… LastBelowP:6 Handled:0} {Context:6aa086f1… LastBelowP:7 …}]`; `--- FAIL: …/a_registration_below_P_held_when_the_mark_is_decided (10.08s)`; `FAIL … scan 10.319s`; revert exit 0.
- `mm-vmail-position-ahead` (re-cut: context line `if !registered && !decided[k] {`). Header command `TestTheAnswerNeverRunsAheadOfTheHandledPosition`: `marks_answer_live_test.go:166: the answer names handled 10 for 775e7b40…, ahead of the position 8 its library wrote`; `--- FAIL: TestTheAnswerNeverRunsAheadOfTheHandledPosition (13.00s)`; `FAIL … scan 13.236s`; revert exit 0.
- `mm-service-answer-newest-copy` (re-cut: replaces `if marker, ok := below(newest, p); ok && marker == "" { return newest.Sequence, true, nil }` with `return newest.Sequence, true, nil`; its hunk header also moves from the stale `-765` to `-839`). Header command (`-timeout 120s -run '^TestTheAnswerNamesTheLastCopyAfterATakeover$/^a_restart'`): `marks_answer_live_test.go:130: the replay at P is answered &{P:15 Contexts:[{Context:ba0aabbe… LastBelowP:13 Handled:0} {Context:e5fe47e1… LastBelowP:14 Handled:0}]}, want applied with each context's last copy below P [{Context:ba0aabbe… LastBelowP:8 Handled:0} {Context:e5fe47e1… LastBelowP:9 Handled:0}]`; `--- FAIL: …/a_restart's_replay_at_P,_part_(2)_bound_as_the_service_binds_it (12.59s)`; `FAIL … scan 12.841s`; revert exit 0.
- `mm-vmail-zero-after-takeover` (re-cut: `return 0, false, nil` after the `ownCopyBelow` block; the old patch no longer applied). Header command `TestTheAnswerNamesTheLastCopyAfterATakeover`: `marks_answer_live_test.go:114: while the mailbox read fails: fan-out answered the mark abbadf2d… of ses_takeover_answer_0 with {… Applied:…}, want no answer`, `marks_answer_live_test.go:130: the replay at P is answered &{P:14 Contexts:[{Context:ba0aabbe… LastBelowP:0 Handled:0} {Context:e5fe47e1… LastBelowP:0 Handled:0}]}, want … [{… LastBelowP:8 …} {… LastBelowP:9 …}]`; `--- FAIL: …/a_takeover (16.83s)`, `--- FAIL: …/a_restart's_replay_at_P,_part_(2)_bound_as_the_service_binds_it (20.91s)`; `FAIL … scan 38.139s`; revert exit 0.
- After every revert, `git apply --check` of all 31 controls that patch `marks_apply.go`: all apply, with no change to the file between the reverts and the checks.

## Checks on the final tree
- `gofmt -l packages/envoy/internal/fanout/scan/marks_apply.go packages/envoy/internal/fanout/scan/marks_apply_live_test.go`: no output.
- `go -C packages/envoy vet -tags natslive -p 2 ./internal/fanout/scan/`: exit 0.
- Final run of the answer rows: see "Final run" below.

## Departures and what I am not sure of
- Main's gap-marker row: "a context whose only message below P is a gap marker" cannot be built as written, since every registered context's mailbox holds its registration marker (below P) first. The row's mailbox below P holds the registration marker and a `repository_withheld` gap marker and no copy. "Unacknowledged by fan-out": fan-out writes no native position, so the row checks the answer's `Handled` 0 and that the gap marker is still stored at its own sequence after the answer.
- The gap marker comes from the live path: the context's scope names a project (P2) the authority writer never reads, so a GitHub event it follows is withheld from it with `repository_withheld`. Retention, stream_replaced and rebuild_complete markers are not exercised; like every gap marker they carry no `Envoy-Source-*` headers, so `below` never took them for a source below P before the fix either. Only the registration marker names a source, and it is the one this fix stops counting as a copy.
- The new control also fails the second and third new rows (logged above); its header names only the first, as the brief asks.
- Test time: other roles' runs loaded the pod. During the loaded green run and the control runs, rows took 17-38 s. In the final run every row took 7.2-14.7 s, and in the red run the new rows took 7.6 s, 8.0 s and 12.1 s. No row waits on a fixed bound longer than 1 s (`requireNoAnswer` of the held row). The 25 s limit therefore holds outside heavy pod load, and the loaded runs exceeded it.
- `answerApplied`'s judgement keeps its rule: a context the decision held registered is always named (also with `LastBelowP` 0, as before); one registered since is named where its mailbox shows a copy or its registration marker below P. A context registered since the decision whose every message below P has expired would be left out, as under ApplyFix's rule.
- `marks_apply_live_test.go` now imports `internal/bus` and `internal/contracts`; the scan test target already depends on both (`rig_live_test.go` imports them), so Gazelle should change nothing. Not run: Gazelle, Bazel, whole-package suites, the markcheck remote cases.

## Final run (after all control reverts, on the final tree)
Command: `go -C packages/envoy test -tags natslive -p 2 -parallel 1 -count=1 -v -run '^TestApplyMarkAnswersEachContextsPositions$' ./internal/fanout/scan/`
```
--- PASS: TestApplyMarkAnswersEachContextsPositions (0.00s)
    --- PASS: TestApplyMarkAnswersEachContextsPositions/copies_waiting_in_each_context (14.65s)
    --- PASS: TestApplyMarkAnswersEachContextsPositions/a_context_whose_only_message_below_P_is_its_registration_marker (13.04s)
    --- PASS: TestApplyMarkAnswersEachContextsPositions/a_context_whose_mail_below_P_is_withheld_behind_a_gap_marker (9.48s)
    --- PASS: TestApplyMarkAnswersEachContextsPositions/a_registration_below_P_held_when_the_mark_is_decided,_with_no_copy_below_P (10.72s)
    --- PASS: TestApplyMarkAnswersEachContextsPositions/a_registration_above_P_stored_before_the_answer_goes (7.19s)
    --- PASS: TestApplyMarkAnswersEachContextsPositions/a_registration_below_P_held_when_the_mark_is_decided (10.61s)
ok  	github.com/sjawhar/envoy/internal/fanout/scan	65.805s
```
Every row is under 25 s in this run.

## Scratch
Run logs: `/legion/scratch/tmp/impl9512/lastbelowb.G3yS/` (red, green, others, each control, final), with the cut copies in `cut/`. Outside the tree.
