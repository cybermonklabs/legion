package api

// 20261212131942 dispatch-body-check: the routes that record a text the daemon later posts on an
// issue ask Dispatch's server to check that text before they record anything, and the routes that
// read a document version read it from what Dispatch's version answer carries: register_gate the
// requirement blocks from `typed_blocks`, register_plan each task's text from its block's content
// range. Previously the daemon checked each text with a copy of Dispatch's block splitter and
// parsed or cut each version's Markdown itself, linked from Dispatch's module. Dispatch now reads
// Markdown with one engine, which the daemon does not link, so the daemon asks that engine's
// answers instead and refuses exactly what Dispatch refuses.
//
// `POST /legion/v1/roots/close` (the reason), `POST /legion/v1/defects/report` (the defect),
// `POST /legion/v1/defects/withdraw` (the reason), `POST /legion/v1/phase/backward` (the post the
// move makes for the phase its task stands in) and `POST /legion/v1/gates/register` on a basis
// (the reason) each send the text to Dispatch's `POST /api/v2/body-checks` and refuse it with
// Dispatch's own words, under the codes each route answered before (`CLOSE_REASON_TOO_LONG`,
// `DEFECT_TEXT_TOO_LONG`, `DEFECT_REASON_TOO_LONG`, `BACKWARD_REASON_TOO_LONG`, their
// `_DECISION_BLOCK` siblings and `REASON_HOLDS_DECISION_BLOCK`). Each can now also answer
// `502 DISPATCH_FAILED` and record nothing: when Dispatch does not answer the check, or a
// Dispatch of an earlier build answers that it has no such route, the refusal names the check and
// the operation to retry.
//
// register_gate answers the same `502 DISPATCH_FAILED` when a version answer carries no
// `typed_blocks`, as a Dispatch of an earlier build serves it, rather than read that version as one
// that marks no requirement. `POST /legion/v1/plans/register` answers `502 PLAN_UNREADABLE`, the
// code it gives a version answered without blocks, for one whose blocks carry no `content_from`
// and `content_to`, rather than cut a task's text from its opening line and fence. A backward move
// the workflow judges for another phase than the one whose post the route checked is refused with
// `409 BACKWARD_STALE_ENTRY`, the code a move of a run of accepting that is over already
// answered, and changes nothing.
//
// No shape of a request or an answer moves: each refusal is a Failure, `code` and `error`, as every
// other refusal is, so the entry adds no row to any table. A plugin of an older contract reads
// `DISPATCH_FAILED` and `PLAN_UNREADABLE` as the retryable failures it already reads on these
// routes.
const dispatchBodyCheckContract = 20261212131942

func init() {
	registerEntry(contractEntry{id: dispatchBodyCheckContract, slug: "dispatch-body-check"})
}
