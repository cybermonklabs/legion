package issues

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
)

// IssueReadAtACutText says what the /api/v2 read of one issue answers at a past time and what it refuses there.
const IssueReadAtACutText = "At a cut the route reads the issue from its newest state event at or before the cut, with the documents " +
	"that existed then and have not been removed since, and an issue made after the cut is 404 ISSUE_NOT_FOUND. include= answers blocks, " +
	"comment_count, open_asks, children, progress, approval_gate, checks and check_heads from the same time: progress.tasks counts the " +
	"task items of the primary document's newest version at the cut, and plan_needed_by and a child's plan_needs are " +
	"absent. checks and check_heads hold the checks of " + checkkit.VersionAtACutText + ", with the results recorded by then, and compare nothing, " +
	"so at= is 400 AS_OF_NOT_SERVED. " + checkkit.TypelessVersionAtACutText + " include= with design_gates, reach, referenced_by_count, legion, blocker_evidence, plan_needs, " +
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

// RefuseIssueReadAtCut refuses what the query of the /api/v2 read of one issue asks that no record gives
// at a past time. The handler calls it before it reads anything.
func RefuseIssueReadAtCut(w http.ResponseWriter, r *http.Request, query IssueReadV2Query) bool {
	refusals := make([]error, len(issueMembersNotReadAtACut))
	for index, member := range issueMembersNotReadAtACut {
		refusals[index] = apiform.RefuseFormAtCut(r.Context(), slices.Contains(query.Include, member.name), "include="+member.name, strings.TrimSuffix(member.reason, "."))
	}
	refusals = append(refusals, apiform.RefuseFormAtCut(r.Context(), query.At != checkkit.NoCommitNamed, "at", "where a commit stands is a GitHub read now"))
	return core.RefuseAtCut(w, r, refusals...)
}

// IssueReadAbsentFields are the members that the /api/v2 read of one issue leaves out at a past time.
func IssueReadAbsentFields() []asof.AbsentField {
	return slices.Concat([]asof.AbsentField{
		{Pointer: "/components/ids", Reason: asof.ReasonComponents, StillRequired: requiredByComponentsLine},
		{Pointer: "/components/unknown", Reason: asof.ReasonComponents, StillRequired: requiredByComponentsLine},
		{Pointer: "/plan_needed_by", Reason: selectedPlanNeedsAtTheCut},
		{Pointer: "/children/*/plan_needs", Reason: selectedPlanNeedsAtTheCut},
		{Pointer: "/checks/*/deciding_results/*/commit_answer", Reason: asof.ReasonGitHub},
		{Pointer: "/checks/*/deciding_results/*/check_words_moved", Reason: asof.ReasonUndatedBlockIndex},
		{Pointer: "/checks/*/deciding_results/*/not_counted", Reason: asof.ReasonResultQualification},
		{Pointer: "/check_heads/*/compared_with", Reason: asof.ReasonGitHub},
		{Pointer: "/check_heads/*/compared_nothing", Reason: asof.ReasonGitHub},
		{Pointer: "/check_heads/*/ci", Reason: asof.ReasonGitHub},
		{Pointer: "/check_heads/*/sha256", Reason: asof.ReasonUndatedBlockIndex},
	}, checkFieldsAtACut("/checks/*"), checkFieldsAtACut("/check_heads/*"), asof.StillRequiring(sharedWithInboxRow, asof.AskFields("/open_asks/*"),
		"/open_asks/*/anchor/block_id", "/open_asks/*/approval/documents",
	), asof.DocumentFields("/artifacts/*"), asof.DocumentFields("/approval_gate/*"))
}

func checkFieldsAtACut(check string) []asof.AbsentField {
	return []asof.AbsentField{
		{Pointer: check + "/pass_stands", Reason: asof.ReasonGitHub},
		{Pointer: check + "/ci_unread", Reason: asof.ReasonGitHub},
		{Pointer: check + "/version", Reason: asof.ReasonUndatedBlockIndex},
		{Pointer: check + "/repo", Reason: asof.ReasonCheckRepository},
	}
}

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
