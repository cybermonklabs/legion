# Brief: the applied answer names only mail copies as a context's last copy below the mark (INFRA-9512)

Read `/legion/scratch/tmp/impl9512/brief-common.md` first (rules, pod limits, controls form, report). Then `report-apply-fix.md` (the last change to this code and its rows) and `scan/marks_apply.go`'s `answerApplied`, `lastBelow`, `below` and `ownCopyBelow` (`scan/partition.go`).

## The ruling (INFRA-9512's architect, reading (B))
The applied answer's `LastBelowP` for a context is the mailbox sequence of the last **mail copy** whose source is below P, 0 for a context with none. A marker (registration, rebuild, gap: any message carrying `native.HeaderMarker`) is never that copy. Why: fan-out compares the session's native position `mailbox_seq`, and nothing guarantees `mailbox_seq` passes the registration marker (the INFRA-8631 rule lets an accounted write advance it past a marker only after activation, and the registration marker is the activation point), so naming the marker could keep `handled < LastBelowP` forever and the owner would never freeze.

Today `below()` takes any mailbox message with `Envoy-Source-*` headers, and the registration marker carries them (`native/header.go`'s `BuildFanoutMarkerHeader`), so a context whose newest message below P is its marker is answered with the marker's sequence.

## Careful: the registration judgement
`answerApplied` also uses `lastBelow` to decide whether a context registered since the decision was registered below P (`if last == 0 && !decided[k] { continue }`, with its comment: a registration stores its marker at its own source). Under (B) that judgement must still see the marker: a context registered below P with no copy below P is named with `LastBelowP` 0; a context registered above P is left out. Keep the two apart (e.g. lastBelow answers the last copy and whether the context's registration marker is below P); keep the existing rows' outcomes.

## Goal, test first
1. Rows in `TestApplyMarkAnswersEachContextsPositions` (`scan/marks_apply_live_test.go`, natslive), each failing on the current code first:
   - a context whose only message below P is its registration marker is named with `LastBelowP` 0 (today: the marker's sequence);
   - a context registered below P after the decision with no copy below P is still named, with `LastBelowP` 0 (it must not be dropped once markers stop counting);
   - the existing rows (copies waiting; a registration held at decision; a registration above P left out) keep passing.
2. The fix in `scan/marks_apply.go`, and `lastBelow`'s doc comment: the last mail copy below the mark, 0 for none; a marker is never it.
3. A control `controls/mm-apply-answer-names-marker.patch` (header in the existing form: check `marks-v-mail`, rule "the last copy below the mark is a mail copy, never a marker", the test and command) that counts markers again; it must fail the first new row; prove and reverse it.
4. Every other control that patches `marks_apply.go` still applies (`git apply --check`); re-cut any your edit moved, keeping its header and break, and show each re-cut failing its test.
5. Run by name the answer rows and `TestTheAnswerNeverRunsAheadOfTheHandledPosition`, `TestAMarkDecidedWhileItsSessionsPutIsInFlightIsAnsweredOnceItSettles`; `go vet -tags natslive -p 2 ./internal/fanout/scan/`; `gofmt -l`.

Writable: `scan/marks_apply.go`, `scan/marks_apply_live_test.go`, `controls/mm-apply-answer-names-marker.patch` and re-cuts of controls on `marks_apply.go`. Tell MmVmailC (`write agent://MmVmailC`) when it is in: its case (1) then expects `LastBelowP` 0 for the never-resumed session's marker-only context.

Report path: `/legion/scratch/tmp/impl9512/report-lastbelow-b.md`.
