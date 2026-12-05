package api

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

// IssueStatusRequest is the controller's set_status: the status to write on Issue, todo, backlog or
// icebox, the sequence of the caller's reading of the issue, and the two arguments Dispatch's
// parent rule asks for (R24 of dispatch://INFRA-3320). Children goes with a backlog or icebox:
// "include" moves each open issue under Issue with it (Dispatch's include_children) and "unlink"
// takes each open child out from under it (unlink_children); a move that would leave a child in
// work under Issue needs one of them. Parent goes with a todo: "include" moves each issue above
// Issue that is not in work to in_progress with it (include_parent), which a todo under a parent
// out of work needs.
type IssueStatusRequest struct {
	GrantID string `json:"grantId"`
	Issue   string `json:"issue"`
	Status  string `json:"status"`
	// ExpectedSequence is the Dispatch sequence (last_seq) of the reading of the issue that the
	// caller decided this status on. It is required and at least 1: Go's int64 cannot tell an
	// absent member from 0, so the route refuses both as a blank field.
	ExpectedSequence int64  `json:"expectedSequence,omitempty"`
	Children         string `json:"children,omitempty"`
	Parent           string `json:"parent,omitempty"`
}

// Invalid is the refusal of a word of req the route does not take (StatusRefusal),
// NoStatusRefusal for none: the status is todo, backlog or icebox (StatusNotTaken); children is
// include or unlink (ChildrenNotTaken), with a backlog or icebox (ChildrenWithTodo); parent is
// include (ParentNotTaken), with a todo (ParentOutOfTodo). The route answers it 400 with its code
// and its message (issueStatus, and rerunChild for its parent argument), and `legion issue status`
// refuses it as a usage error, in the words of its own flags, before it reaches the daemon.
func (req IssueStatusRequest) Invalid() StatusRefusal {
	switch {
	case req.Status != "todo" && req.Status != "backlog" && req.Status != "icebox":
		return StatusNotTaken
	case req.Children != "" && !childrenArgument(req.Children):
		return ChildrenNotTaken
	case req.Children != "" && req.Status == "todo":
		return ChildrenWithTodo
	case req.Parent != "" && !parentArgument(req.Parent):
		return ParentNotTaken
	case req.Parent != "" && req.Status != "todo":
		return ParentOutOfTodo
	}
	return NoStatusRefusal
}

// StatusRefusal is which word of an IssueStatusRequest the route refuses, and why (Invalid). Its
// code and its message are the route's answer (Code, Message); a caller that words the refusal in
// terms of its own reads which one it is.
type StatusRefusal int

const (
	// NoStatusRefusal is a request whose words the route takes.
	NoStatusRefusal StatusRefusal = iota
	// StatusNotTaken is a status other than todo, backlog or icebox.
	StatusNotTaken
	// ChildrenNotTaken is a children argument other than include or unlink.
	ChildrenNotTaken
	// ChildrenWithTodo is a children argument with a todo.
	ChildrenWithTodo
	// ParentNotTaken is a parent argument other than include.
	ParentNotTaken
	// ParentOutOfTodo is a parent argument with a backlog or icebox.
	ParentOutOfTodo
)

// statusRefusalAnswers is the route's code and message of each StatusRefusal.
var statusRefusalAnswers = [...]struct{ code, message string }{
	NoStatusRefusal:  {},
	StatusNotTaken:   {"INVALID_STATUS", "status must be todo, backlog, or icebox"},
	ChildrenNotTaken: {"INVALID_CHILDREN", "children must be include or unlink"},
	ChildrenWithTodo: {"INVALID_CHILDREN", "children goes with backlog or icebox, which move an issue out of work"},
	ParentNotTaken:   {"INVALID_PARENT", "parent must be include"},
	ParentOutOfTodo:  {"INVALID_PARENT", "parent goes with todo, which moves an issue into work"},
}

// Code is the code the route answers refusal with, "" for NoStatusRefusal.
func (refusal StatusRefusal) Code() string { return statusRefusalAnswers[refusal].code }

// Message is the message the route answers refusal with, "" for NoStatusRefusal.
func (refusal StatusRefusal) Message() string { return statusRefusalAnswers[refusal].message }

// childrenArgument says whether word is a children argument the route takes: include or unlink.
func childrenArgument(word string) bool {
	return word == intake.IncludeArgument || word == intake.UnlinkArgument
}

// parentArgument says whether word is a parent argument the route takes: include.
func parentArgument(word string) bool {
	return word == intake.IncludeArgument
}

// StatusCallResponse is the answer of a status call that writes one issue's status, the
// controller's set_status and an architect's rerun_child, once the call's transaction has
// committed: each status write the call queued, in the order it queued them (decision 5 of
// dispatch://INFRA-4730), none where the call writes no status (a todo on an issue in Legion's
// work). Each write is counted on the record of an issue the daemon records before Dispatch echoes
// it, so an issue the controller parks stops before the answer, and Dispatch takes it when its row
// runs, at the sequence of the caller's reading. A caller below the contract that names the writes
// (chainContract) is served the empty object it has always read (shapeAnswer).
type StatusCallResponse struct {
	Queued []QueuedStatusWrite `json:"queued"`
}

// MarshalJSON keeps `queued` an array on the wire, empty rather than `null`.
func (sr StatusCallResponse) MarshalJSON() ([]byte, error) {
	type wire StatusCallResponse
	out := wire(sr)
	if out.Queued == nil {
		out.Queued = []QueuedStatusWrite{}
	}
	return json.Marshal(out)
}

// QueuedStatusWrite is one status write a status call queued (intake.QueuedWrite): its issue, the
// status the write gives it, and the outbox row that writes it, which runs on the issue's own lane.
type QueuedStatusWrite struct {
	Issue  string `json:"issue"`
	Status string `json:"status"`
	Row    int64  `json:"row"`
}

// queuedOf is the writes result queued, as an answer names them.
func queuedOf(result intake.Result) []QueuedStatusWrite {
	queued := make([]QueuedStatusWrite, len(result.Queued))
	for i, write := range result.Queued {
		queued[i] = QueuedStatusWrite{Issue: write.Issue, Status: write.Status, Row: write.Row}
	}
	return queued
}

// issueOfOwnProject is the project step of every route that writes an issue's status for its
// caller (set_status, release_children, rerun_child; daemon API contract entry 20261129202346).
// Each route takes it before it reads or queues anything of the issue, and the step makes no
// Dispatch call of its own. A key that is no issue key is refused 400 INVALID_ISSUE. An issue of
// another Dispatch project than the daemon's is refused 403 ISSUE_OF_ANOTHER_PROJECT, and the
// refusal names the issue, its project and the daemon's project. This is the rule the Dispatch
// consumer reads an event's key with (intake's projectIssueKey): the consumer drops every event of
// another project, so no record of this daemon follows such an issue, and its status is not this
// daemon's to write; the outbox keeps to the same rule for every row (claim.KeyOfOwnProject). A
// server given no Dispatch project (a test's) takes every issue key as its own (ownDispatchIssue).
func (s *server) issueOfOwnProject(w http.ResponseWriter, r *http.Request, key string) bool {
	if !claim.IsIssueKey(key) {
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_ISSUE", fmt.Sprintf("%q is not a Dispatch issue key", key))
		return false
	}
	if !s.ownDispatchIssue(key) {
		s.writeFailure(w, r, http.StatusForbidden, "ISSUE_OF_ANOTHER_PROJECT", fmt.Sprintf(
			"%s is an issue of the Dispatch project %s, and this daemon runs the Dispatch project %s, so it does not write the status of %s. Nothing was read or written for any issue of this request.",
			key, claim.KeyProject(key), s.dispatchProject, key))
		return false
	}
	return true
}

// callerOf is who a status call is made for, as its writes' log lines name it
// (intake.StatusWriteLanded) and as the event of its write names its asker (intake.StatusRowAsker):
// `operator` (intake.OperatorCaller) for a controller grant the operator's bearer minted,
// `controller session <session>` for one a controller session minted, and `<role> claim <token>`
// for a claim's grant, `architect claim <token>` on the architect routes. It names the identity
// that minted the grant and never the grant's id, which is the bearer of its calls and is never
// logged (credential.Grant.ID).
func callerOf(grant credential.Grant) string {
	switch {
	case grant.Operator:
		return intake.OperatorCaller
	case grant.Controller:
		return controllerSessionCaller(grant.Session)
	default:
		return string(grant.Role) + " claim " + string(grant.Claim)
	}
}

// issueStatus is the controller's set_status, and the operator's `legion issue status`. It answers
// its refusals in this order (daemon API contract entry 20261129202346): a blank field, where a
// missing or non-positive expectedSequence is blank too (400 MISSING_FIELD); the grant (redeem's
// GRANT_* refusals); a grant that is not a controller grant (403 CONTROLLER_REQUIRED); the project
// step (issueOfOwnProject: 400 INVALID_ISSUE, 403 ISSUE_OF_ANOTHER_PROJECT), which makes no
// Dispatch call; then a word the route does not take (Invalid: INVALID_STATUS, INVALID_CHILDREN,
// INVALID_PARENT).
//
// Then it reads the issue, and each issue above it on its Dispatch chain, from Dispatch, and
// applies one call that brings the copy of Dispatch's issues up to date with those reads and
// decides over it in one transaction (intake.StatusCall, the workflow's statusCall; decision 5 of
// dispatch://INFRA-4730): at the caller's reading, which the copy refuses 409 ISSUE_CHANGED where
// it shows the issue past expectedSequence; on a known chain; with the children argument where a
// backlog or icebox would leave a child in work under the issue (CHILDREN_ARGUMENT_REQUIRED) and
// the parent argument where a todo would put it in work under a parent that is not
// (PARENT_ARGUMENT_REQUIRED). The write is queued as a status row on the issue's lane, fenced on
// expectedSequence (the daemon's callFence), so Dispatch refuses it over a status move by someone
// other than the daemon that the copy did not hold yet, which the controller is told of (decision
// 12); any other event after that reading refuses nothing, since a write made inside the route
// would have landed before it. The write is counted on the issue's record before Dispatch echoes
// it (R16), and so is the status it writes on each issue the daemon records that its children or
// parent include moves. A todo on an issue in Legion's work writes no status: on a root whose
// architect claim failed it starts that claim again in its session, as on any issue in work it is
// the issue's own todo (R20). An issue the daemon does not record is recorded, where its todo
// makes it one the daemon takes, from Dispatch's answer to the write (the outbox, through
// intake.ApplyOwnStatusWrite).
func (s *server) issueStatus(w http.ResponseWriter, r *http.Request) {
	var req IssueStatusRequest
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) || !s.requireFailureFields(w, r, field{"grantId", req.GrantID}, field{"issue", req.Issue}, field{"status", req.Status}) {
		return
	}
	if req.ExpectedSequence < 1 {
		s.writeFailure(w, r, http.StatusBadRequest, "MISSING_FIELD", "expectedSequence is required")
		return
	}
	grant, ok := s.redeem(w, r, req.GrantID)
	if !ok {
		return
	}
	if !grant.Controller {
		s.writeFailure(w, r, http.StatusForbidden, "CONTROLLER_REQUIRED", "issue status requires a controller grant")
		return
	}
	if !s.issueOfOwnProject(w, r, req.Issue) {
		return
	}
	if refusal := req.Invalid(); refusal != NoStatusRefusal {
		s.writeFailure(w, r, http.StatusBadRequest, refusal.Code(), refusal.Message())
		return
	}
	if s.dispatch == nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "DISPATCH_UNAVAILABLE", "Dispatch is unavailable")
		return
	}
	reads := s.dispatchReads()
	if _, ok := reads.issue(w, r, req.Issue); !ok {
		return
	}
	if result, ok := s.applyStatusCall(w, r, "issues/status", intake.StatusCall{Op: intake.SetStatusCall, Caller: callerOf(grant),
		Issues: []intake.StatusCallIssue{{Key: req.Issue, Status: req.Status, Children: req.Children, Parent: req.Parent,
			Seq: req.ExpectedSequence}},
		Readings: reads.readings(r.Context(), []string{req.Issue})}); ok {
		s.writeAnswer(w, r, AnswerStatusCall, http.StatusOK, StatusCallResponse{Queued: queuedOf(result)})
	}
}
