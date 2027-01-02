package issues

import (
	"context"

	"fmt"
	"log/slog"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func (s *Server) issueAtTheCut(ctx context.Context, read *IssueDetail, trees bool) error {
	asof.LeaveOut(ctx, "/design_gates", "/"+model.ReferencedByCountKey, "/conversation_nodes")
	asof.LeaveOut(ctx, "/pull_request")
	asof.LeaveOut(ctx, "/plan_needs", "/plan_needed_by")
	child := asof.ElementsOf("/children")
	for index := range read.Children {
		asof.LeaveOut(ctx, child(index)+"/plan_needs")
	}
	asof.LeaveOutReach(ctx, read.Route, "")
	if IssueClaimSession(read.Claim) != "" {
		asof.LeaveOut(ctx, "/holder_state", "/last_seen", "/takeable_at")
	}
	if read.Components.Mode == "explicit" {
		asof.LeaveOut(ctx, "/components/ids", "/components/unknown")
	}
	tasks, err := s.TasksAtTheCut(ctx, []string{read.Key})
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
			documentkit.ApprovalAtTheCut(ctx, &approval.ArtifactApproval, artifact(index))
		}
	}
	documentkit.ApprovalGateAtTheCut(ctx, read.ApprovalGate, "")
	return s.AskReads().LeaveOut(ctx, asks, asof.ElementsOf("/open_asks"), trees)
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

func (s *Server) TasksAtTheCut(ctx context.Context, keys []string) (map[string]*model.ProgressCount, error) {
	return TasksAtTheCut(ctx, s.Deps.Store.Pool, keys)
}

func TasksAtTheCut(ctx context.Context, q store.Queryer, keys []string) (map[string]*model.ProgressCount, error) {
	tasks := map[string]*model.ProgressCount{}
	if len(keys) == 0 {
		return tasks, nil
	}
	rows, err := q.Query(ctx, tasksAtTheCutStatement, keys)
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
