package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func refuseAtCut(w http.ResponseWriter, r *http.Request, refusals ...error) bool {
	for _, refusal := range refusals {
		if refused := (*apicode.Refused)(nil); errors.As(refusal, &refused) {
			writeError(w, r, refused.Code, refused.Message)
			return true
		}
	}
	return false
}

// refuseListingFilterAtCut refuses a listing at a cut that sends a filter the records at the cut
// cannot evaluate (apiform.RefuseAtCut): route_status reads the route roster now, and pinned
func refuseListingFilterAtCut(w http.ResponseWriter, r *http.Request) bool {
	return refuseAtCut(w, r,
		apiform.RefuseAtCut(r, "route_status", "the route roster keeps no history, so a listing at a past time cannot filter by route_status"),
		apiform.RefuseAtCut(r, "pinned", "the pins of a person keeps no history, so a listing at a past time cannot filter by pinned"))
}

func refuseThreadPageAtCut(w http.ResponseWriter, r *http.Request) bool {
	return refuseAtCut(w, r, apiform.RefuseThreadPageAtCut(r))
}

func (s *server) issueAtTheCut(ctx context.Context, read *issueDetail, trees bool) error {
	asof.LeaveOut(ctx, "/design_gates", "/"+model.ReferencedByCountKey)
	asof.LeaveOut(ctx, "/pull_request")
	asof.LeaveOut(ctx, "/plan_needs", "/plan_needed_by")
	child := asof.ElementsOf("/children")
	for index := range read.Children {
		asof.LeaveOut(ctx, child(index)+"/plan_needs")
	}
	asof.LeaveOutReach(ctx, read.Route, "")
	if issueClaimSession(read.Claim) != "" {
		asof.LeaveOut(ctx, "/holder_state", "/last_seen", "/takeable_at")
	}
	if read.Components.Mode == "explicit" {
		asof.LeaveOut(ctx, "/components/ids", "/components/unknown")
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
	artifact := asof.ElementsOf("/artifacts")
	for index := range read.Artifacts {
		if approval := read.Artifacts[index].Approval; approval != nil {
			approvalAtTheCut(ctx, &approval.ArtifactApproval, artifact(index))
		}
	}
	approvalGateAtTheCut(ctx, read.ApprovalGate, "")
	return s.askReads().LeaveOut(ctx, asks, asof.ElementsOf("/open_asks"), trees)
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
	place := asof.ElementsOf(prefix)
	for index := range issues {
		at := place(index)
		if counted, ok := tasks[issues[index].Key]; ok {
			issues[index].Progress.Tasks = counted
		}
		asof.LeaveOutReach(ctx, issues[index].Route, at)
		if issueClaimSession(issues[index].Claim) != "" {
			asof.LeaveOut(ctx, at+"/claim_liveness")
		}
		if issues[index].Components.Mode == "explicit" {
			asof.LeaveOut(ctx, at+"/components/ids", at+"/components/unknown")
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
