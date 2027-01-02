package issues

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
)

// IssueReadAtACutText says what the /api/v2 read of one issue answers at a past time and what it refuses there.
const IssueReadAtACutText = "At a cut the route reads the issue from its newest state event at or before the cut, with the documents " +
	"that existed then and have not been removed since, and an issue made after the cut is 404 ISSUE_NOT_FOUND. include= answers blocks, " +
	"comment_count, open_asks, children, progress and approval_gate from the same time: progress.tasks counts the " +
	"task items of the primary document's newest version at the cut, and plan_needed_by and a child's plan_needs are " +
	"absent. coverage answers spec_artifact_id, has_plan and the requirements of the " +
	"spec's newest version at the cut, with no state, checks, plan_tasks or gaps. collaborators answers people, from the assignee and " +
	"the events by then, and no agents. close answers the state, the revision and how the issue had closed by then, with no request " +
	"and, for an issue open then, no blockers; close_verification is 400 AS_OF_NOT_SERVED. pull_requests and verification are absent, " +
	"since no record gives either at a past time. What the caller may see is decided by what they may see now. " +
	"include= with design_gates, reach, referenced_by_count, legion, blocker_evidence, plan_needs, " +
	"pull_request, conversation_nodes, check_in, check_in_reminders, timeline or milestones is 400 AS_OF_NOT_SERVED at a cut, and the refusal names the member: no " +
	"record gives it at a past time."

var issueMembersNotReadAtACut = []struct{ name, reason string }{
	{"design_gates", asof.ReasonNoEvent},
	{"reach", asof.ReasonLiveness},
	{model.ReferencedByCountKey, asof.ReasonGraph},
	{"legion", "The Legion intake keeps only the newest state of an issue."},
	{"blocker_evidence", "The evidence reads the current plan, steps and pull requests of the issue."},
	{"plan_needs", selectedPlanNeedsAtTheCut},
	{"pull_request", asof.ReasonPullRequest},
	{"conversation_nodes", asof.ReasonGraph},
	{"check_in", checkInAtTheCut},
	{"check_in_reminders", checkInAtTheCut},
	{"timeline", "The timeline reads the present plans, runs, pull requests and descendants of the issue."},
	{"milestones", "The milestone list checks missing tasks against the current selected plan."},
}

const checkInAtTheCut = "A check-in keeps only its newest state, and its reminders are read with it."

// RefuseIssueReadAtCut refuses the members of the /api/v2 read of one issue that no record gives at a
// past time. The handler calls it before it reads anything.
func RefuseIssueReadAtCut(w http.ResponseWriter, r *http.Request, query IssueReadV2Query) bool {
	refusals := make([]error, len(issueMembersNotReadAtACut), len(issueMembersNotReadAtACut)+1)
	for index, member := range issueMembersNotReadAtACut {
		refusals[index] = apiform.RefuseFormAtCut(r.Context(), slices.Contains(query.Include, member.name), "include="+member.name, strings.TrimSuffix(member.reason, "."))
	}
	refusals = append(refusals, apiform.RefuseFormAtCut(r.Context(), query.CloseVerification != "", "close_verification",
		"What a delivery still lacks is judged on the present checks and pull requests"))
	return core.RefuseAtCut(w, r, refusals...)
}

// IssueReadAbsentFields are the members that the /api/v2 read of one issue leaves out at a past time.
func IssueReadAbsentFields() []asof.AbsentField {
	return slices.Concat([]asof.AbsentField{
		{Pointer: "/components/ids", Reason: asof.ReasonComponents, StillRequired: requiredByComponentsLine},
		{Pointer: "/components/unknown", Reason: asof.ReasonComponents, StillRequired: requiredByComponentsLine},
		{Pointer: "/plan_needed_by", Reason: selectedPlanNeedsAtTheCut},
		{Pointer: "/children/*/plan_needs", Reason: selectedPlanNeedsAtTheCut},
	}, asof.StillRequiring(sharedWithInboxRow, asof.AskFields("/open_asks/*"),
		"/open_asks/*/anchor/block_id", "/open_asks/*/approval/documents",
	), asof.DocumentFields("/artifacts/*"), asof.DocumentFields("/approval_gate/*"), []asof.AbsentField{
		{Pointer: "/verification", Reason: asof.ReasonPullRequest + " The listener's CI record keeps only the present stamp of a head."},
		{Pointer: "/coverage/requirements/*/state", Reason: asof.ReasonGraph},
		{Pointer: "/coverage/requirements/*/checks", Reason: asof.ReasonGraph},
		{Pointer: "/coverage/requirements/*/plan_tasks", Reason: asof.ReasonGraph},
		{Pointer: "/coverage/requirements/*/gaps", Reason: asof.ReasonGraph},
		{Pointer: "/coverage/gaps", Reason: asof.ReasonGraph},
		{Pointer: "/collaborators/agents", Reason: "issue_role_session_holders and issue_role_holder_revisions keep only the present holders of an issue's roles, so no record gives every agent of the issue at the cut."},
		{Pointer: "/pull_requests", Reason: asof.ReasonPullRequest},
		{Pointer: "/close/blockers", Reason: "What blocks a close is judged on the present checks, pull requests and child issues.", StillRequired: requiredByCloseState},
		{Pointer: "/close/request", Reason: "A repeat of a refused close request replaces its record in issue_close_requests, so no record gives the newest request at the cut.", StillRequired: requiredByCloseState},
	})
}

const requiredByCloseState = "GET /api/v2/issues/{key}/close answers this same schema, and VerifiedCloseStateSchema of packages/contracts requires this member."

const sharedWithInboxRow = "GET /api/v2/me/inbox answers this same schema, and packages/envoy-client reads each ask of the Inbox as an InboxRow of packages/contracts, whose type requires this member."

const requiredByComponentsLine = "The web app draws the components of an issue from a type that requires this member, and asks for no past time."

// IssueReadV2AtTheCut finishes the /api/v2 answer of one issue read at a past time: it counts the task
// items of the primary document then, and leaves out what no record of that time gives.
func (s *Server) IssueReadV2AtTheCut(ctx context.Context, answer *IssueReadV2, trees bool) error {
	if answer.Components.Mode == "explicit" {
		asof.LeaveOut(ctx, "/components/ids", "/components/unknown")
	}
	if answer.Blocks != nil {
		asof.LeaveOut(ctx, "/plan_needed_by")
	}
	if answer.Children != nil {
		child := asof.ElementsOf("/children")
		for index := range *answer.Children {
			asof.LeaveOut(ctx, child(index)+"/plan_needs")
		}
	}
	if answer.ApprovalGate != nil {
		documentkit.ApprovalGateAtTheCut(ctx, *answer.ApprovalGate, "")
	}
	if answer.Progress != nil {
		tasks, err := s.TasksAtTheCut(ctx, []string{answer.Key})
		if err != nil {
			return err
		}
		if counted, ok := tasks[answer.Key]; ok {
			answer.Progress.Tasks = counted
		}
	}
	if answer.OpenAsks == nil {
		return nil
	}
	open := make([]model.Ask, len(*answer.OpenAsks))
	for index := range open {
		open[index] = (*answer.OpenAsks)[index].Ask
	}
	return s.AskReads().LeaveOut(ctx, open, asof.ElementsOf("/open_asks"), trees)
}
