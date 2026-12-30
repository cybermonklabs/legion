package issues

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// refuseListingFilterAtCut refuses a listing at a cut that sends a filter the records at the cut
// cannot evaluate (refuseParameterAtCut): route_status reads the route roster now, and pinned
func refuseListingFilterAtCut(w http.ResponseWriter, r *http.Request) bool {
	return core.RefuseParameterAtCut(w, r, "route_status",
		"the route roster keeps no history, so a listing at a past time cannot filter by route_status") ||
		core.RefuseParameterAtCut(w, r, "pinned",
			"the pins of a person keeps no history, so a listing at a past time cannot filter by pinned")
}

func (s *Server) issueAtTheCut(ctx context.Context, read *core.IssueDetail, trees bool) error {
	core.LeaveOut(ctx, "/design_gates", "/"+model.ReferencedByCountKey)
	core.LeaveOut(ctx, "/pull_request")
	core.LeaveOut(ctx, "/plan_needs", "/plan_needed_by")
	child := core.ElementsOf("/children")
	for index := range read.Children {
		core.LeaveOut(ctx, child(index)+"/plan_needs")
	}
	core.LeaveOutRouteReach(ctx, read.Route, "")
	if issueClaimSession(read.Claim) != "" {
		core.LeaveOut(ctx, "/holder_state", "/last_seen", "/takeable_at")
	}
	if read.Components.Mode == "explicit" {
		core.LeaveOut(ctx, "/components/ids", "/components/unknown")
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
	artifact := core.ElementsOf("/artifacts")
	for index := range read.Artifacts {
		if approval := read.Artifacts[index].Approval; approval != nil {
			core.ApprovalAtTheCut(ctx, &approval.ArtifactApproval, artifact(index))
		}
	}
	core.ApprovalGateAtTheCut(ctx, read.ApprovalGate, "")
	_, err = s.AskFieldsAtTheCut(ctx, asks, core.ElementsOf("/open_asks"), trees)
	return err
}

func (s *Server) issueSummariesAtTheCut(ctx context.Context, issues []displaymodel.IssueSummary, prefix string) error {
	keys := make([]string, len(issues))
	for index := range issues {
		keys[index] = issues[index].Key
	}
	tasks, err := s.tasksAtTheCut(ctx, keys)
	if err != nil {
		return err
	}
	place := core.ElementsOf(prefix)
	for index := range issues {
		at := place(index)
		if counted, ok := tasks[issues[index].Key]; ok {
			issues[index].Progress.Tasks = counted
		}
		core.LeaveOutRouteReach(ctx, issues[index].Route, at)
		if issueClaimSession(issues[index].Claim) != "" {
			core.LeaveOut(ctx, at+"/claim_liveness")
		}
		if issues[index].Components.Mode == "explicit" {
			core.LeaveOut(ctx, at+"/components/ids", at+"/components/unknown")
		}
	}
	return nil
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

func (s *Server) tasksAtTheCut(ctx context.Context, keys []string) (map[string]*model.ProgressCount, error) {
	tasks := map[string]*model.ProgressCount{}
	if len(keys) == 0 {
		return tasks, nil
	}
	rows, err := s.Deps.Store.Pool.Query(ctx, tasksAtTheCutStatement, keys)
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
