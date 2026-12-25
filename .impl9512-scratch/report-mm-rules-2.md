# Report: block mm-rules (INFRA-9512), second worker — DONE

Workspace: /legion/workspaces/cybermonklabs/legion/infra-9512. No commit, no jj or git write (only `git apply` / `git apply -R`
of the control patches on the working copy, each reversed). No Bazel. No subagents.

## Starting state (checked)

`go -C packages/envoy test -parallel 1 -count=1 ./internal/fanout/marks/` at start: FAIL, exactly the six tombstone rows of
TestApplyMarkTable that the first report predicted (tombstone ended (a), (c), (m), two rows each: got case "b"), since
`native.MarkTombstone` now has `Case`.

## Files changed (all under packages/envoy/internal/fanout/)

- `marks/marks.go`: interim `tombstoneEndCase` removed.
- `marks/mark.go`: a late mark at a tombstone of its binding at or below its N answers ended with `t.Case` and `t.N`; the binding-0
  stale rule carries a why-comment; `olderEnd` reports the shared `unkeptEndCase`.
- `marks/records.go`: `unkeptEndCase` (= b), the case fan-out reports wherever it keeps no end that names one (architect, plan v54
  and v55), used by `olderEnd` and by the reconcile's tombstone over a standing copy.
- `marks/end.go`: `ApplyEnd` body and its helpers (`endOf`, `underWriteBack`, `atStanding`, `besideTake`, `atEnded`, `endsRecord`,
  `endedAct`, `entryOf`, `owed`).
- `marks/reconcile.go` (new): `ReconcileInput`, `ReconcileAction`, `Reconcile`, `UnionHeldChange` and helpers.
- `marks/BUILD.bazel` (new, by hand; the caller runs Gazelle): `go_library` `marks` (deps listenerwire, listenerwire/native;
  visibility //packages/envoy:__subpackages__); `go_test` `marks_test`, `size = "small"`, external test package (deps :marks,
  listenerwire, listenerwire/native), `data = ["//packages/contracts:fixtures/envoy-native/marks.json"],  # keep`.
- `marks/mark_test.go`: `tombstoneOf` builds the tombstone with `Case` (reflection and the skip field gone; all eight tombstone rows
  run); new row for the decided older-binding answer with a kept entry.
- `marks/ids_test.go`: `vectorRow` takes each row out of the map; the test checks the three keyless rows (end (m) at binding 2 and
  3, end (c) at binding 0) and fails for any `lane_msg_ids` row left unchecked.
- `marks/end_test.go` (written again), `marks/reconcile_test.go` (new).
- `controls/`: 55 new patches, listed below.

## Tests (each first seen failing, then passing)

Command: `go -C packages/envoy test -parallel 1 -count=1 -run '^(<Name>)$' ./internal/fanout/marks/`, one process at a time.

- TestApplyMarkTable: RED on the six tombstone rows (got case "b"), then PASS after the `t.Case` change. The new row "a mark of a
  binding below a standing record's answers ended with its binding's kept entry's case and N" passed at once (behaviour predates it).
- TestWakeIDsAreKeyedAndStable: passed at its first run (ids.go already hashed binding_generation); its five controls fail it.
- TestApplyEndTouchesOnlyItsBinding, TestAnEndReadsStoredHeadsSeparatelyFromForwardingStatus, TestAnEndUnderAPendingView,
  TestAnOlderBindingsEndBAppliesBesideATake, TestAReplayRetiresOnlyTheSnapshot, TestANinthPriorEndDropsTheOldest,
  FuzzApplyEndIsIdempotent (17 seeds): all RED against the stub (`ApplyEnd` returned nil), then PASS.
  FuzzApplyEndIsIdempotent also fuzzed: `go test -parallel 1 -count=1 -run '^$' -fuzz '^FuzzApplyEndIsIdempotent$' -fuzztime 45s`
  → `fuzz: elapsed: 45s, execs: 81775`, `PASS`.
- TestTheReconcileDecisionTable, TestDecisionFourEndsARecordWithNoLiveContext, TestTheHeldChangeIsTheUnionOfBothChanges: RED
  against stubs (46 failing rows), then PASS. Two later rows (a record of an earlier N beside a key that holds only pending, under
  envoy_session_marks alone and under both) RED (`--- FAIL: …is_not_deleted…`, `…is_not_ended…`), then PASS after the fix below.
- Using the change (a scratch test, deleted after): `ApplyEnd` with a nil `Source` wrote the standing record ended (c) — a defect
  (endOf's default named an own retirement). Fixed: endOf names no end for an unknown source, so `ApplyEnd` answers `EndAct{}`.
  Regression row "an end with no source names no end and touches nothing" RED, then PASS.

Final runs, on the final tree:

```
$ go -C packages/envoy test -parallel 1 -count=1 ./internal/fanout/marks/
ok  	github.com/sjawhar/envoy/internal/fanout/marks	0.025s
$ go -C packages/envoy vet ./internal/fanout/marks/      # no output
$ gofmt -l packages/envoy/internal/fanout/marks/          # no output
```
`-v` shows `--- PASS` for all 19 top-level tests and no SKIP.

## ApplyEnd as built (end.go)

- Pending: PendingOwnPut and ReconcileUnsettled → Wait for every source. PendingWrittenBack whose deposed write has not landed
  (`landed`, as ApplyMark): OwnRetirement waits; Retire writes ended (m) at the view's Revision (the standing record at its N where
  one stands, otherwise the written-back mark's record at Mark.N), EndsPending; a keyed end of Mark's owner, binding and N writes
  the written-back mark's record ended by it at Revision, EndsPending; every other end waits.
- Standing record: an end of its owner and binding at N >= the record's N ends it at the end's N (answered ended; (b) owes its
  binding's requests); an end that a prior_ends entry holds is a replay under the entry's snapshot; an end (b) of the owner and a
  lower binding applies beside the take (record stays standing, gains the entry with HeadsAt and At, requests owed, answered
  ended), or with Answered set and no entry is a dropped entry's replay (nothing, answered ended); an end (b) of the owner that ends
  nothing owes the retirement of its binding's decoded contexts, and where any Unanswered head is held it sets AnswerAfterHeld and
  answers nothing yet (also where it found a request); otherwise it answers standing at the record's N where it found a request,
  else stale; every other end (another owner, an (a) that ends nothing) answers stale at the record's N.
- Ended record: its own end (case and N) is a replay under its snapshot; an end (b) of its binding at or above an end (a)'s N
  replaces it; an entry's end is a replay of the entry; anything else writes nothing and answers the record's case and N.
- Tombstone: removed with its binding and N. No record: absent. Retire and OwnRetirement with no standing mark: EndAct{}.
- Requests (`owed`): wire-registered heads within the snapshot (same KV_envoy_context_records identity, revision <= its last seq),
  Decoded naming the end's owner and binding (Lost included); Unanswered registered heads are Held; Void never.

## Reconcile as built (reconcile.go)

- ReconcileInput: Record, Copy (pointers, nil where no key), Changed (a MarkHeldChange word, "" at a plain start or takeover),
  FanoutRecord (a held session's union), Term (this owner's activation term; its StreamID is envoy_fanout's current identity),
  At (the reconcile's time, a written tombstone's deleted_at), Heads and Unattributed (EndCDue's input for Decision 4 rule (1)).
- ReconcileAction (struct, copy rules' order): DeleteRecord, Forward (*MarkRecord), EndC (the caller applies the end (c) as
  ApplyEnd's OwnRetirement, copy first), Copy (*MarkCopy), Pending (*MarkPending: the view pending again). Zero = settled.
- Order of rules: a held union's FanoutRecord (absent → decided as envoy_fanout alone over no record; found → no tombstone
  deletes the record); at a plain start a copy of this owner's term is skipped; a key holding pending is settled where the record
  holds its N or a later N of its owner (copy from the record, not pending), else the view is pending again, a key holding pending
  alone read as no copy (and a record beside it gets its copy keeping pending, never deleted or ended); then the branches: record
  newer → copy rewritten; one version and one term → settled; one version, different terms → the later term's write wins (current
  envoy_fanout identity over an earlier one; higher counter within one) and the other is rewritten; copy newer → by change (plain:
  tombstone deletes, an end is written forward, else written back with pending: from the record, to prior, or to a key holding
  pending alone; marks or both: forward, a tombstone deletes unless found; envoy_fanout alone: rebuilt from the record, forward
  only an end of the record's owner and binding at or above its N that the standing record lacks, no delete); record alone →
  marks alone deletes, both ends by (c) where EndCDue answers true for a standing record, else its copy; copy alone → marks or
  both forward, envoy_fanout alone writes prior back or a tombstone, plain start forwards an end or writes back with pending.
- Decided (plan v55, relayed by Main): the tombstone over a live copy with no record (envoy_fanout alone, no prior) takes the
  copy's own end case, or (b) where the copy is standing; deleted_at = ReconcileInput.At; one constant `unkeptEndCase` serves it
  and the older-binding answer. Rows assert both branches.
- UnionHeldChange: Changed = each store changed in either; Before = earlier.Before; After = now.After; FanoutRecord = the earlier
  change's, or now's where the earlier holds none.

## Controls (55 patches in packages/envoy/internal/fanout/controls/)

Each in the existing form (header naming the control, its check, what it breaks, the test it must fail and the exact command;
then a unified diff with a/ b/ paths from the repo root). Each: `git apply --check` ok, applied, its named test run with
`go -C packages/envoy test -parallel 1 -count=1 -run '^<Test>$' ./internal/fanout/marks/` and seen to FAIL, then `git apply -R`.
On the final tree all 55 pass `git apply --check` and every hunk's first context line matches the file at its stated line (no
offsets). end.go and reconcile.go patches were proven again after the last code changes, with the lines below.

| Control | Test | Failing line |
| --- | --- | --- |
| mm-rules-take-with-unanswered | TestApplyMarkTable | `--- FAIL: TestApplyMarkTable/a_take_with_{Decoded_match,_Unanswered}:_no_answer,_no_write` |
| mm-rules-void-not-refused | TestApplyMarkTable | `--- FAIL: TestApplyMarkTable/a_take_with_{Decoded_match,_Void}:_not_owner` |
| mm-vmail-take-refused | TestApplyMarkTable | `--- FAIL: TestApplyMarkTable/a_newer_binding's_mark_over_an_older_binding's_standing_record_whose_end_(b)_has_not_applied_takes_it` |
| mm-vrecord-older-binding-takes | TestApplyMarkTable | `--- FAIL: TestApplyMarkTable/a_mark_of_a_binding_above_0_and_below_an_ended_record's_answers_ended` |
| mm-vcopy-create-under-end | TestApplyMarkTable | `--- FAIL: TestApplyMarkTable/a_create_while_its_owner's_end_key_names_its_N_answers_ended` |
| mm-vcopy-ended-no-write | TestApplyMarkTable | `--- FAIL: TestApplyMarkTable/a_replay_under_a_write-back's_pending_view_with_a_live_head_and_the_owner's_end_key_naming_the_pending_N` |
| mm-vcopy-cr06-tombstone-n-only | TestApplyMarkTable | `--- FAIL: TestApplyMarkTable/over_a_tombstone_of_binding_g_at_N,_a_first_mark_of_binding_g_+_1_at_N_1_creates_its_record` |
| mm-vrecord-mark-waits | TestANinthPriorEndDropsTheOldest | `end_test.go:338: a mark over an ended record of 8 entries = marks.NoAnswer{}, want a Retake that waits for no entry` |
| mm-vrecord-drop-early | TestANinthPriorEndDropsTheOldest | `end_test.go:340: a ninth entry: prior_ends = …` |
| mm-vrecord-dropped-replay-retires | TestANinthPriorEndDropsTheOldest | `end_test.go:346: the dropped end's replay:` |
| mm-rules-entry-kept-after-key | TestANinthPriorEndDropsTheOldest | `end_test.go:379: cycle 3: one binding's cycles keep …, want at most one entry of each kind` |
| mm-rules-end-waits-authority | TestAnEndReadsStoredHeadsSeparatelyFromForwardingStatus | `--- FAIL: …/an_end_(a)_that_ends_the_record_applies_and_answers_at_once_over_every_authority` |
| mm-rules-endb-drops-h2 | TestAnEndReadsStoredHeadsSeparatelyFromForwardingStatus | `--- FAIL: …/an_end_(b)_that_ends_the_record_requests_H1_and_H2,_holds_the_Unanswered_context_and_requests_nothing_for_Void` |
| mm-rules-endb-requests-void | TestAnEndReadsStoredHeadsSeparatelyFromForwardingStatus | same row as above |
| mm-rules-end-stale-before-authority | TestAnEndReadsStoredHeadsSeparatelyFromForwardingStatus | `--- FAIL: …/an_end_(b)_that_ends_no_record_over_only_an_Unanswered_head_has_no_answer_until_that_read_answers` (rewritten for the new code) |
| mm-rules-answer-after-held-with-request | TestAnEndReadsStoredHeadsSeparatelyFromForwardingStatus | `--- FAIL: …/an_end_(b)_that_ends_no_record,_finding_a_request_and_an_Unanswered_head,_owes_the_request_and_has_no_answer_until_that_read_answers` |
| mm-rules-end-matched-by-binding | TestAReplayRetiresOnlyTheSnapshot | `--- FAIL: …/a_replay_leaves_out_a_context_of_the_ended_binding_registered_after_the_end_first_applied` |
| mm-vmail-end-other-binding | TestApplyEndTouchesOnlyItsBinding | `--- FAIL: …/an_end_(a)_of_a_newer_binding_touches_nothing` |
| mm-vmail-older-b-ends-record | TestAnOlderBindingsEndBAppliesBesideATake | `end_test.go:279: binding 1's end (b) wrote the record ended …, want it standing at binding 2` |
| mm-vcopy-pending-ends-only-on-replay | TestAnEndUnderAPendingView | `--- FAIL: …/under_PendingWrittenBack_at_revision_0,_an_end_(a)_of_that_N_applies_at_that_revision_and_ends_the_view` |
| mm-vcopy-cr68-no-answer-at-tombstone | TestApplyEndTouchesOnlyItsBinding | `--- FAIL: …/CR68:_an_end_at_a_tombstone_answers_removed_with_the_tombstone's_binding_generation_and_N` |
| mm-vcopy-cr68-no-answer-when-absent | TestApplyEndTouchesOnlyItsBinding | `--- FAIL: …/CR68:_an_end_with_no_record_and_no_copy_answers_absent` |
| mm-vcopy-cr69-echo-record | TestApplyEndTouchesOnlyItsBinding | `--- FAIL: …/an_end_(a)_of_a_newer_binding_touches_nothing` (and the CR69 rows) |
| mm-vowner-answer-id-unkeyed | TestWakeIDsAreKeyedAndStable | `ids_test.go:118: MarkAnswerID of "a mark's answer: …" = …44a7…, want …5600…` |
| mm-vowner-answer-id-no-n | TestWakeIDsAreKeyedAndStable | `ids_test.go:188: marks of two N share an answer's id` |
| mm-vowner-answer-id-no-pub | TestWakeIDsAreKeyedAndStable | `ids_test.go:185: a retry under another publication_id shares its answer's id` |
| mm-vowner-wake-id-unkeyed | TestWakeIDsAreKeyedAndStable | `ids_test.go:90: WakeID of "a first wake: …" = …8a16…, want …e31b…` |
| mm-vcopy-cr50-lapse-copy-id | TestWakeIDsAreKeyedAndStable | `ids_test.go:179: a lapse wake at the copy wake's lowest record shares its id …` |
| mm-vrecord-union | TestVisibilityTable | `visibility_test.go:39: differing lists:` |
| mm-vrecord-first-64 | TestVisibilityTable | `visibility_test.go:39: 65 keys:` |
| mm-vrecord-empty-unknown | TestVisibilityTable | `visibility_test.go:39: an empty shared list:` |
| mm-vmail-hold-ended-binding | TestReleasedByTable | `release_test.go:52: beside a standing mark, a context of a retained (b)'s owner and binding: ReleasedBy = …, false; want …, true` |
| mm-vmail-release-after-entry-goes | TestReleasedByTable | `release_test.go:52: a lower generation with no entry: ReleasedBy = …, true; want …, false` |
| mm-vrecord-release-dropped-binding | TestReleasedByTable | `release_test.go:52: a lower generation whose entry was dropped: ReleasedBy = …, true; want …, false` |
| mm-vmail-c-no-context | TestEndCDueTable | `endc_test.go:62: neither the binding's nor generation-0 contexts: EndCDue = true, want false` |
| mm-vmail-c-gen0-ignored | TestEndCDueTable | `endc_test.go:62: no context of the binding and the owner's generation-0 contexts all own-retired: EndCDue = false, want true` |
| mm-rules-unreadable-head-retired | TestEndCDueTable | `endc_test.go:62: an Unreadable head of the binding beside own-retired ones: EndCDue = true, want false` |
| mm-rules-unattributed-ignored | TestEndCDueTable | `endc_test.go:62: own-retired heads of the binding with unattributed set: EndCDue = true, want false` |
| mm-vcopy-skip-by-version | TestTheReconcileDecisionTable | `--- FAIL: …/a_plain_start:_an_earlier-term_raise_newer_than_its_record_is_written_back_from_the_record_with_pending` |
| mm-vcopy-skip-earlier-process-term | TestTheReconcileDecisionTable | `--- FAIL: …/a_plain_start:_a_record_newer_than_its_copy_rewrites_the_copy` (and the write-back rows) |
| mm-vcopy-cr03-tie-unsettled | TestTheReconcileDecisionTable | `--- FAIL: …/CR3:_a_tie_of_a_copy_under_the_current_identity_over_a_record_under_an_earlier_one_rewrites_the_record` |
| mm-vcopy-cr10-forward-any-store | TestTheReconcileDecisionTable | `--- FAIL: …/CR10:_envoy_fanout_alone:_a_copy_holding_prior_with_no_record_is_written_back_to_prior` |
| mm-vcopy-cr11-delete-under-fanout | TestTheReconcileDecisionTable | `--- FAIL: …/CR11:_envoy_fanout_alone:_a_record_with_no_copy_gets_its_copy_and_is_not_deleted` |
| mm-vcopy-cr11-tombstone-deletes-record | TestTheReconcileDecisionTable | `--- FAIL: …/CR11:_envoy_fanout_alone:_a_restored_tombstone_newer_than_its_record_rewrites_the_copy_and_keeps_the_record` |
| mm-vcopy-cr12-raise-forward | TestTheReconcileDecisionTable | `--- FAIL: …/CR12:_envoy_fanout_alone:_a_copy_newer_than_its_record_is_rebuilt_from_the_record,_nothing_forward` |
| mm-vcopy-cr14-tombstone-both-changed | TestTheReconcileDecisionTable | `--- FAIL: …/CR14:_both:_a_live_copy_with_no_record_is_written_forward,_not_tombstoned` |
| mm-vcopy-cr15-writeback-after-repair | TestTheReconcileDecisionTable | `--- FAIL: …/CR15:_envoy_session_marks_alone:_a_live_copy_with_no_record,_holding_prior,_is_taken_as_applied_and_lost_and_written_forward` |
| mm-vcopy-cr19-copy-not-delete | TestTheReconcileDecisionTable | `--- FAIL: …/CR19:_envoy_session_marks_alone:_a_record_with_neither_copy_nor_tombstone_is_deleted` |
| mm-vcopy-cr21-settle-by-union-alone | TestTheReconcileDecisionTable | `--- FAIL: …/CR21:_a_held_session's_settle:_fanout_record_absent,_a_live_copy_and_no_prior:_a_tombstone_and_nothing_forward` |
| mm-vcopy-cr39-pending-only-live | TestTheReconcileDecisionTable | `--- FAIL: …/CR39:_a_key_that_holds_only_pending_under_a_new_envoy_session_marks:_nothing_forward,_the_view_pending_again` |
| mm-vcopy-cr40-pending-again | TestTheReconcileDecisionTable | `--- FAIL: …/CR40:_a_key_that_holds_only_pending_beside_a_record_of_its_N_is_settled:_the_copy_from_the_record,_the_view_not_pending` |
| mm-vcopy-end-live | TestDecisionFourEndsARecordWithNoLiveContext | `reconcile_test.go:189: own-retired heads: a record with a live context of its binding stands:` |
| mm-vcopy-end-none | TestDecisionFourEndsARecordWithNoLiveContext | `reconcile_test.go:189: own-retired heads: a record whose binding's contexts all retired ends by (c):` |
| mm-vcopy-end-no-context | TestDecisionFourEndsARecordWithNoLiveContext | `reconcile_test.go:189: own-retired heads: a record of whose binding no context exists, beside a live generation-0 context, stands:` |
| mm-vcopy-reconcile-any-cause | TestDecisionFourEndsARecordWithNoLiveContext | `reconcile_test.go:189: own-retired heads: a record whose binding's contexts an end (b)'s requests retired before the loss stands:` |

Names: `mm-rules-entry-kept-after-key` (first worker's name for the block's unnamed "an entry kept after its key no longer names
it"); `mm-rules-end-matched-by-binding` (my name for the block's "an end matched by owner and binding alone", read as retirements
matched by owner and binding with no snapshot bound). These and the other `mm-rules-*` are beyond the Verification's: no record run.

## Departures from the block text, and choices it left open

1. Both open questions are closed by the architect (plan v54, v55; relayed by Main): an older binding's mark answers ended with its
   binding's kept entry, else (b) at its own N; a binding-0 mark below a higher standing binding answers stale; the reconcile's
   tombstone over a standing copy takes (b). Nothing is open.
2. An end above a standing record's N ends it at the end's N (Ended.N = the end's N), so a later mark at or below it is ended.
3. An end (b) at or above (not only at) an end (a)'s N replaces it; an end (a) above an ended record's N writes nothing and answers
   the record's case and N.
4. Changed at Main's direction to follow the block and spec v17 component 5 ("waits on the same retry list for an unanswered one
   before it answers"): an end (b) that ends no record and has any Held context sets AnswerAfterHeld and has no answer yet, also
   where it found a decoded context of its binding; it still owes that context's retirement request at once. New row in
   TestAnEndReadsStoredHeadsSeparatelyFromForwardingStatus ("…finding a request and an Unanswered head, owes the request and has no
   answer until that read answers"): RED against the old code, then GREEN. New control mm-rules-answer-after-held-with-request
   (the old behaviour) fails that row; mm-rules-end-stale-before-authority rewritten for the new code and proven again.
5. Another owner's end, and an (a) that ends nothing, answer stale at the standing record's N with no request.
6. The dropped-entry replay rule (Answered, no entry) applies to an end (b) of the standing record's owner and a lower binding, as
   the block states; over an ended record an end no entry holds answers the record's case and N.
7. Retire and OwnRetirement with no standing mark and no written-back view: EndAct{} (no write, no answer, no wait).
8. Held lists only wire-registered Unanswered heads, since a wire-retired head is no request.
9. prior_ends supersession keeps the first worker's design: an end (a) or (b) replaces its owner's earlier entry of that case (the
   end key it was written over; MarkPriorEnd does not record whether the owner's or the .op key put it); (c) or (m) its binding's.
10. Reconcile ties are decided by the literal tie rule before the change rules (the winner stands, the other is rewritten from it;
    a winning tombstone deletes the record except under envoy_fanout alone or where a held union found the record).
11. A held union with fanout_record absent is decided as envoy_fanout alone over no record; a record read now is not considered.
12. A key holding pending alone written by the reconcile carries the written-back create copy's version and this owner's term.
13. A record beside a key holding pending alone that its N does not settle keeps standing and gets its copy keeping pending,
    whichever store changed (copy rules: "not in this branch, whichever store changed"), never deleted or ended by (c).
14. TestDecisionFourEndsARecordWithNoLiveContext does not assert "the restored-record alert counts it": the alert is outside the
    core (component 7 / mm-restore); the row asserts the record stands.
15. mm-vcopy-end-live and mm-vcopy-reconcile-any-cause patch `allRetiredOwn` in endc.go, the mechanism rule (1) uses; they fail
    TestDecisionFourEndsARecordWithNoLiveContext (and also TestEndCDueTable). mm-vmail-c-no-context patches EndCDue;
    mm-vcopy-end-no-context patches Reconcile.
16. FuzzApplyEndIsIdempotent applies an end, then applies it again to the state the first left: the written record, the view no
    longer pending where the act ended it, and Answered set where the first act answered.

## Not done here, by the brief's limits

- No Bazel, no Gazelle (the caller runs Gazelle and the remote `//packages/envoy/internal/fanout/marks:marks_test`).
- No control record runs (the remote route's job); `mm-rules-*` controls have none.
