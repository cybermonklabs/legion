package core

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func RefuseAtCut(w http.ResponseWriter, r *http.Request, refusals ...error) bool {
	for _, refusal := range refusals {
		if refused := (*apicode.Refused)(nil); errors.As(refusal, &refused) {
			WriteError(w, r, refused.Code, refused.Message)
			return true
		}
	}
	return false
}

func RefuseThreadPageAtCut(w http.ResponseWriter, r *http.Request) bool {
	return RefuseAtCut(w, r, apiform.RefuseThreadPageAtCut(r))
}

// IssueSummariesAtTheCut finishes listed issues read at a past time: it counts the task items of each
// one's primary document then, and leaves out what no record of that time gives. at names the place
// of an issue in the answer.
func (s *Server) IssueSummariesAtTheCut(ctx context.Context, issues []*displaymodel.IssueSummary, at func(index int) string) error {
	keys := make([]string, len(issues))
	for index := range issues {
		keys[index] = issues[index].Key
	}
	tasks, err := s.TasksAtTheCut(ctx, keys)
	if err != nil {
		return err
	}
	for index, issue := range issues {
		place := at(index)
		if counted, ok := tasks[issue.Key]; ok {
			issue.Progress.Tasks = counted
		}
		asof.LeaveOutReach(ctx, issue.Route, place)
		if issue.Claim != nil && issue.Claim.Actor.Kind == "session" && issue.Claim.Actor.ID != "" {
			asof.LeaveOut(ctx, place+"/claim_liveness")
		}
		if issue.Components.Mode == "explicit" {
			asof.LeaveOut(ctx, place+"/components/ids", place+"/components/unknown")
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

// TasksAtTheCut counts the task items of the primary document of each of the issues whose present count
// is of another version than the document's newest one at the cut.
func (s *Server) TasksAtTheCut(ctx context.Context, keys []string) (map[string]*model.ProgressCount, error) {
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

// QueryListingAtCut sends the statement of a list at a past time with the planner settings it is
// written for.
func (s *Server) QueryListingAtCut(ctx context.Context, listQuery string, arguments []any, scan func(pgx.Rows) error) error {
	batch := &pgx.Batch{}
	store.QueueLocalSetting(batch, "plan_cache_mode", "force_custom_plan")
	store.QueueLocalSetting(batch, "enable_material", "off")
	batch.Queue(listQuery, arguments...).Query(scan)
	return s.Deps.Store.Pool.SendBatch(ctx, batch).Close()
}

// IssueListOpenFilterAtCut is IssueListOpenFilter over asof.IssueRowsAtCut.
const IssueListOpenFilterAtCut = `(not $6::boolean or i.open)`

// ListingChangedAtCut names the term of a list at a past time that holds the issues changed since then.
const ListingChangedAtCut = "changed_issues"

// ListingChangedTermAtCut builds the issues that changed since the cut and that filter, a condition on
// the issue i, admits, once for every read of asof.IssueRowsAtCut in the statement. Each column that no
// filter of the request names stays empty, since building it reads the events of each of those issues;
// updatedAsked says whether one names the time of the last update.
func ListingChangedTermAtCut(cut, filter, updatedAsked string) string {
	const byPriority = `(cardinality($7::smallint[]) > 0 or $8::boolean)`
	return ListingChangedAtCut + ` as materialized (
		select i.key, i.project_key, i.status, i.rank, i.created_at,
		       case when $5::text[] <> '{}' then i.labels else '{}' end as labels,
		       case when ` + byPriority + ` then i.priority end as priority,
		       case when ` + byPriority + ` or $3 <> '' then i.parent_key end as parent_key,
		       case when ` + updatedAsked + ` then i.updated_at end as updated_at,
		       case when $6::boolean then i.closed_at is null end as open,
		       case when $9::timestamptz is not null or $10::timestamptz is not null then i.closed_at end as closed_at
		from issues i
		where ` + asof.IssuesChangedAfter("i", cut) + ` and ` + filter + `
	)`
}

// IssuePriorityFilterTermsAtCut are the terms that a list at a past time filters by priority with, over
// rows (asof.IssueRowsAtCut): they walk up from the issues that hold no priority of their own.
func IssuePriorityFilterTermsAtCut(rows, cut, projectFilter string) string {
	return `priority_candidates as (
		select i.key, i.parent_key, i.priority from ` + rows + ` i
		where (cardinality($7::smallint[]) > 0 or $8::boolean) and i.priority is null
		  and ` + projectFilter + ` and ` + IssueListOpenFilterAtCut + `
	), ` + refs.IssuePriorityTermsOverRows("priority_candidates", "priority_inherited",
		`join public.issues present_parent on present_parent.key = c.parent_key`+
			asof.IssueThen("present_parent", cut, "p", "key", "parent_key", "priority")) + `, priority_none as (
		select s.key from priority_candidates s
		where $8::boolean and not exists (select 1 from priority_inherited p where p.key = s.key)
	)`
}
