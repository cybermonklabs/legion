package api

// 20261130065724 architect-escalation: an architect asks the project's controller to act on an
// agent or to move a tree to the backlog, which only the controller does. `POST
// /legion/v1/escalations` takes `api.EscalateRequest` (`grantId`; `requestId`, a UUID the call
// names itself by and keeps across its retries; and `reason`, the architect's words and evidence)
// and answers the empty object every fact route answers (AnswerEmptyObject). It queues one
// controller notice of kind `architect-escalation` on the architect's own issue, `role`
// `architect` and `reason` the architect's words (record.ArchitectEscalationNotice), which the
// outbox publishes to the project's controller's role topic as an escalation, and it changes
// nothing else: no claim, phase, status or grant. A request under a `requestId` the same
// architect's claim already sent queues nothing and is answered the same, so a call retried
// across a daemon restart sends one notice. It takes an architect's grant alone (`403
// ARCHITECT_REQUIRED`), whose claim is an architect of its own issue's tree now (`403
// ISSUE_OUTSIDE_TREE`, and `404 ISSUE_NOT_FOUND` where the daemon records no such issue), and a
// UUID `requestId` (`400 INVALID_REQUEST_ID`). Why: the controller is the one role that acts on an
// agent or moves a tree to the backlog, and another agent's Envoy message does not reach it. The
// held phase's escalation (`POST /legion/v1/phase/retry`, decision `escalate`) does not move. A
// plugin below this entry calls no such route, and a daemon below it answers the route with the
// catch-all `404`. No other route, request, key or value moves.
const architectEscalationContract = 20261130065724

func init() {
	registerEntry(contractEntry{
		id: architectEscalationContract, slug: "architect-escalation",
		answerRoutes: []answerRoutes{{answer: AnswerEmptyObject, routes: []string{"POST /legion/v1/escalations"}}},
	})
}
