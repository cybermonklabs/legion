package api

import "github.com/cybermonklabs/legion/packages/daemon/internal/record"

// 20261203053525 defect-calls: dispatch://INFRA-5580 (Task 9 of its plan) -- a role reports a
// defect of the change once the task's last step passed, the owning architect withdraws one, a
// root whose work merged closes by its checks, and a merged issue whose close waits is held under a
// word of its own. Four surfaces move. The phase `verifying`, in which a merged issue waits for the
// checks of its goal, and the issues' `closeWait`, which names what the close waits for, are the
// verifying entry's (verifyingContract), which stands below this one.
// `POST /legion/v1/defects/report` (`api.DefectReportRequest`: `grantId`, `issue`, `defect`,
// `head`, 40 lowercase hex, and an optional `check`) records a defect of the issue's change for
// its next change and answers `api.DefectReportResponse`: `defect`, the defect's id as a decimal
// string, `state`, `recorded`, `same` (an open defect of the issue whose text, trimmed with its
// white space folded, is the report's) or `joined` (a reason of the issue the report's `check`
// names), and `nextChange`, the generation of the change that will carry it. It moves no phase
// and completes nothing: the role goes on with its step, and no plugin's phase hook closes the
// phase on it. The implementer reports in retro, the merger in merging and in verifying until its
// completion of the merged generation lands, and the owning architect, by the rule of sign_off,
// from retro on, a hold from retro or merging and a parent held before its retro for its children
// included. It refuses `409 DEFECT_BEFORE_LAST_STEP` before the task's last step passed, in
// accepting too, `403 DEFECT_CALLER_NOT_ALLOWED`, `400 DEFECT_TEXT_REQUIRED`,
// `400 DEFECT_TEXT_TOO_LONG` and `400 DEFECT_TEXT_DECISION_BLOCK` (the defect held to Dispatch's
// bounds of a message, as a backward move's reason is), `400 DEFECT_HEAD_REQUIRED`,
// `400 DEFECT_CHECK_INVALID` (a `check` that is no block id of a Dispatch document: over 256 bytes
// or holding a control character), `409 DEFECT_ISSUE_CLOSED`, `409 TREE_LINGERING`,
// `409 DEFECT_LIMIT_REACHED` (an issue that holds twenty open reported defects, past a report that
// is one of them), `400 INVALID_ISSUE` and `404 ISSUE_NOT_FOUND`, and records nothing. The merger
// reports in verifying while its completion of the merged generation is still owed
// (record.Issue.MergerCompletionOwed, which the merge sets and that completion clears), and is
// refused `DEFECT_CALLER_NOT_ALLOWED` there once it has landed; the refusal's own sentence names
// that window.
// `POST /legion/v1/defects/withdraw` (`api.DefectWithdrawRequest`: `grantId`, `issue`, `defect`,
// the id, and `reason`) ends a reported defect for the owning architect, by the rule of sign_off,
// and answers `api.DefectWithdrawResponse`: `defect` and `state`, `withdrawn`. It refuses
// `403 DEFECT_WITHDRAW_NOT_OWNER`, `404 DEFECT_NOT_FOUND`, `409 DEFECT_IS_A_CHECK` (a failed
// check's or a production check's reason, which only a new approved version of the Verification
// document changes), `409 DEFECT_IN_MERGED_CHANGE`, `400 DEFECT_REASON_REQUIRED`,
// `400 DEFECT_REASON_TOO_LONG` and `400 DEFECT_REASON_DECISION_BLOCK` (the reason held to the
// bounds the defect's text is), `400 INVALID_ISSUE` and `404 ISSUE_NOT_FOUND`, and changes
// nothing. A withdrawal is said once in close-wait.md: the stored wait keeps it until a version
// holding it is uploaded. Each refusal's shape is the one every refusal has. Both answers arrive
// whole with their routes, so no contract below this entry records either, and no answer older
// than this entry moves. A next change that carries a defect is not part of this entry: the
// report records the defect and starts nothing.
// `POST /legion/v1/roots/close` gains one refusal, `409 CLOSE_AFTER_MERGE`: close_root of a root
// whose work of this generation merged, which closes by the checks of its goal or by a person's
// done: one that waits in verifying, one with a next change open in any phase, or one whose pull
// request merged before it reached merging (workflow's closeRootRefusal, mergedThisGeneration). It
// changes nothing, and its shape is the one every refusal has, so a caller below this entry is
// answered the code as any other refusal code, which no plugin enumerates.
// `GET /legion/v1/state` serves an `admission.held` entry for an issue in verifying with
// `reason: close_waits`, which `LEGION_HELD_REASONS` names from this entry on
// (record.HeldCloseWaits): a merged issue whose close waits, which no role works and which keeps
// no slot. A caller below this entry's contract knows no such word — its held words are the ones
// before this change — so the daemon serves that entry's `reason` as `at_work`, the word a merged
// issue whose close waits read before this entry gave the wait a word of its own, the one older
// word of the field that stands another in for it (shaping.go's heldReasonStandIn). It is a value
// strip that reads the word's arrival from answers.go's EnumeratedFields, to which this entry adds
// it (`heldReasons`), and follows the contract the caller states, else its pod's lowest:
// `withoutUnadmittedHeldWords`, 219's frozen row of shaping.go's `valueStrips`, so this entry adds
// no row of its own. `at_work` arrived with the field at heldContract, so every reader that knows
// `admission.held` admits it.
// The change ships no store migration: the `defects` table and the issues' wait columns are
// `20261201223437_done_by_checks`'s, which moves the daemon's own record and is no part of this
// number. The notice kind `defect-reported`, which tells the owning architect of a defect another
// role reported, reaches an architect's session as text, as every notice kind does.
const defectCallsContract = 20261203053525

func init() {
	registerEntry(contractEntry{
		id: defectCallsContract, slug: "defect-calls",
		enumeratedValues: []enumeratedValues{
			{answer: AnswerState, keyPath: "admission.held.*.reason", values: []EnumeratedValue{
				{Value: string(record.HeldCloseWaits), Since: defectCallsContract},
			}},
		},
		answers: []Answer{
			// What report_defect did with its defect (`api.DefectReportResponse`). The route arrives
			// with the answer, so no contract below this entry records either.
			{ID: AnswerDefectReport, Routes: []string{"POST /legion/v1/defects/report"}, Since: defectCallsContract},
			// What withdraw_defect did (`api.DefectWithdrawResponse`), arrived with its route as
			// report_defect's answer did.
			{ID: AnswerDefectWithdraw, Routes: []string{"POST /legion/v1/defects/withdraw"}, Since: defectCallsContract},
		},
		identityAnswers: []AnswerID{AnswerDefectReport, AnswerDefectWithdraw},
	})
}

// AnswerDefectReport and AnswerDefectWithdraw are the answers of the two calls this entry adds.
const (
	AnswerDefectReport   AnswerID = "defect-report"
	AnswerDefectWithdraw AnswerID = "defect-withdraw"
)
