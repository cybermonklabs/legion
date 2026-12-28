package api

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// refuseParameterAtCut answers 400 AS_OF_NOT_SERVED, naming parameter, for a request at a cut
func refuseParameterAtCut(w http.ResponseWriter, r *http.Request, parameter, reason string) bool {
	if _, atCut := asof.CutFrom(r.Context()); !atCut || !r.URL.Query().Has(parameter) {
		return false
	}
	writeError(w, r, apicode.AsOfNotServed, parameter+": "+reason+"; send the request with no "+parameter)
	return true
}

// refuseListingFilterAtCut refuses a listing at a cut that sends a filter the records at the cut
// cannot evaluate (refuseParameterAtCut): route_status reads the route roster now, and pinned
func refuseListingFilterAtCut(w http.ResponseWriter, r *http.Request) bool {
	return refuseParameterAtCut(w, r, "route_status",
		"the route roster keeps no history, so a listing at a past time cannot filter by route_status") ||
		refuseParameterAtCut(w, r, "pinned",
			"the pins of a person keeps no history, so a listing at a past time cannot filter by pinned")
}

// refuseThreadPageAtCut refuses a page of threads at a cut (refuseParameterAtCut): order names
func refuseThreadPageAtCut(w http.ResponseWriter, r *http.Request) bool {
	return refuseParameterAtCut(w, r, "order",
		"a page of threads is answered at the present only, so a list at a past time answers no page")
}

func (s *server) issueAtTheCut(ctx context.Context, read *issueDetail, trees bool) error {
	leaveOut(ctx, "/design_gates", "/"+model.ReferencedByCountKey)
	leaveOut(ctx, "/pull_request")
	leaveOut(ctx, issueHandoverMembers("")...)
	leaveOutRouteReach(ctx, read.Route, "")
	if issueClaimSession(read.Claim) != "" {
		leaveOut(ctx, "/holder_state", "/last_seen", "/takeable_at")
	}
	if read.Components.Mode == "explicit" {
		leaveOut(ctx, "/components/ids", "/components/unknown")
	}
	tasks, err := s.tasksAtTheCut(ctx, []string{read.Key})
	if err != nil {
		return err
	}
	if counted, ok := tasks[read.Key]; ok {
		read.Progress.Tasks = counted
	}
	asks := make([]model.Ask, len(read.OpenAsks))
	for index := range read.OpenAsks {
		asks[index] = read.OpenAsks[index].Ask
	}
	artifact := elementsOf("/artifacts")
	for index := range read.Artifacts {
		if approval := read.Artifacts[index].Approval; approval != nil {
			approvalAtTheCut(ctx, &approval.ArtifactApproval, artifact(index))
		}
	}
	approvalGateAtTheCut(ctx, read.ApprovalGate, "")
	_, err = s.askFieldsAtTheCut(ctx, asks, elementsOf("/open_asks"), trees)
	return err
}

func (s *server) issueSummariesAtTheCut(ctx context.Context, issues []displaymodel.IssueSummary, prefix string) error {
	keys := make([]string, len(issues))
	for index := range issues {
		keys[index] = issues[index].Key
	}
	tasks, err := s.tasksAtTheCut(ctx, keys)
	if err != nil {
		return err
	}
	place := elementsOf(prefix)
	for index := range issues {
		at := place(index)
		if counted, ok := tasks[issues[index].Key]; ok {
			issues[index].Progress.Tasks = counted
		}
		leaveOutRouteReach(ctx, issues[index].Route, at)
		leaveOut(ctx, issueHandoverMembers(at)...)
		if issueClaimSession(issues[index].Claim) != "" {
			leaveOut(ctx, at+"/claim_liveness")
		}
		if issues[index].Components.Mode == "explicit" {
			leaveOut(ctx, at+"/components/ids", at+"/components/unknown")
		}
	}
	return nil
}

// issueHandoverMembers is the members of model.IssueHandoverFacts in the answer at place, which a
// read at a cut leaves out: the records at the cut give no status_seq, legion_label_seq or
// legion_label_by (asof.AbsentFields), so the read answers none rather than a null it does not know.
func issueHandoverMembers(place string) []string {
	return []string{place + "/status_seq", place + "/legion_label_seq", place + "/legion_label_by"}
}

var tasksAtTheCutStatement = `
		select i.key,
		       coalesce((
		         select ` + versions.TextOf("v") + ` from artifacts a join artifact_versions v on v.artifact_id = a.id
		         where a.issue_key = i.key and a.is_primary and ` + versions.IsDocument("v") + `
		         order by v.number desc limit 1
		       ), '')
		from issues i
		where i.key = any($1::text[]) and ` + docs.TaskProgressDrift

func (s *server) tasksAtTheCut(ctx context.Context, keys []string) (map[string]*model.ProgressCount, error) {
	tasks := map[string]*model.ProgressCount{}
	if len(keys) == 0 {
		return tasks, nil
	}
	rows, err := s.deps.Store.Pool.Query(ctx, tasksAtTheCutStatement, keys)
	if err != nil {
		return nil, fmt.Errorf("read the primary documents' versions at the cut: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var key, markdown string
		if err := rows.Scan(&key, &markdown); err != nil {
			return nil, err
		}
		counted, err := pmdoc.CountTasksMarkdown(markdown)
		if err != nil {
			slog.Warn("dispatch: the issue read at a cut cannot read the spec's version at the cut; counting no task",
				"issue", key, "error", docs.LoggedError(err))
			counted = pmdoc.TaskProgress{}
		}
		tasks[key] = nil
		if counted.Total > 0 {
			tasks[key] = &model.ProgressCount{Done: counted.Done, Total: counted.Total}
		}
	}
	return tasks, rows.Err()
}

func (s *server) askFieldsAtTheCut(ctx context.Context, asks []model.Ask, at func(index int) string, trees bool) (map[string]bool, error) {
	cut, atCut := asof.CutFrom(ctx)
	if !atCut || len(asks) == 0 {
		return nil, nil
	}
	if err := s.leaveOutPastWaitingOn(ctx, asks, at); err != nil {
		return nil, err
	}
	ids := make([]string, len(asks))
	var unpinned []string
	for index := range asks {
		ids[index] = asks[index].ID
		if anchorNamesNoBlock(asks[index].Anchor) {
			unpinned = append(unpinned, asks[index].ID)
		}
	}
	wordingUnknown, err := s.idsReadAtTheCut(ctx, asof.AsksWordingUnknownStatement, ids, cut)
	if err != nil {
		return nil, fmt.Errorf("read which asks have no wording at the cut: %w", err)
	}
	var undatedBlocks map[string]bool
	if len(unpinned) > 0 {
		if undatedBlocks, err = s.idsReadAtTheCut(ctx, asof.AskAnchorBlocksNotGivenStatement, unpinned, cut); err != nil {
			return nil, fmt.Errorf("read which asks' anchor blocks no record gives at the cut: %w", err)
		}
	}
	for index, ask := range asks {
		place := at(index)
		leaveOut(ctx, place+"/"+model.ReferencedByCountKey, place+"/rewrite")
		leaveOutAskParts(ctx, place, len(ask.Options), ask.Answer != nil)
		if wordingUnknown[ask.ID] {
			leaveOutAskWording(ctx, place, trees)
		}
		if ask.WaitingOnPerson == "" {
			leaveOut(ctx, place+"/waiting_on_person")
		}
		if ask.Approval != nil && len(ask.Approval.Documents) == 0 {
			leaveOut(ctx, place+"/approval/documents")
		}
		if undatedBlocks[ask.ID] {
			leaveOut(ctx, place+"/anchor/block_id")
		}
	}
	return undatedBlocks, nil
}
