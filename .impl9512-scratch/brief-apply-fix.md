# Brief: fix the applied answer's context list (INFRA-9512, block mm-apply's code)

Read `/legion/scratch/tmp/impl9512/brief-common.md` first (rules, pod limits, controls form, report). Then `blocks/mm-apply.md` (the answer's text), spec v19 (`spec-v19.md`, component 4, the mark's answer and its positions), copy rules v7 (`copy-rules-v7.md`, the answer), Verification v17 (`verification-v17.md`, `v-suspended-mail` case (2b)), and the mm-apply reports `report-mm-apply.md` to `-4`.

## The defect (found by MmVmailB's `TestMarksVMail2b` on the remote route, at 521ed5db)
A session holds two contexts; one context's registration (a source below P) is held by INFRA-8633's unavailable hold (fan-out cannot read its topic key) when the mark is decided. After the hold is released and drained, fan-out answers the mark applied, but the answer's contexts name only the open context (`{faddf…:10}`) and leave out the held one, whose last held copy below P is 9 (`internal/fanout/markcheck/marks_vmail_live_test.go:114`). Cause, as MmVmailB read it: `scan/marks_apply.go` `answerApplied` (lines ~720-735) builds the answer's contexts from `job.candidates`, read when the mark is decided; the held registration was not yet applied then, so it is never added. An owner's freeze rule, which waits for each named context's copies, would then never wait for that context's copies.

## Goal
The applied answer names every context of the session registered below P, with its last copy below P, as read once the answer is answerable (after the hold drains, `awaitAnswerable` or its equivalent), not only the candidates read at decision. Test first, in `scan` (natslive): a row (in `TestApplyMarkAnswersEachContextsPositions` or the mm-apply test that pins the answer's contexts) where one context's registration below P is held by the unavailable hold at decision and drains before the answer; it must fail on the current code with the missing context, then pass. Keep every existing answer row passing by name. Name a control that restores the old behaviour (answer from decision-time candidates only) and show it failing the row. Check the spec and copy rules for which contexts the answer names (only those registered below P? also those whose registration is above P?) and follow them; quote the line in your report.

Files: `internal/fanout/scan/marks_apply.go` and the scan test file you add the row to; `controls/<name>.patch`. Other writers: MmServiceB (scan test files of its rows: `marks_bound_live_test.go`, `marks_frontier_held_live_test.go`, replay rows in restore tests), MmVmailB (`internal/fanout/markcheck/`). Re-read each file before each edit. Tell MmVmailB (`write agent://MmVmailB`) when the fix is in the shared tree.

Pod limits: one go process at a time, `-p 2`, tests by name, `-parallel 1`, no Bazel; each row under 25 s.

Report path: `/legion/scratch/tmp/impl9512/report-apply-fix.md`.
