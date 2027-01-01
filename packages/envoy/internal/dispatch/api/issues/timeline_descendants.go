package issues

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const timelineTaskLimit = 1000

type timelineChildIssue struct {
	key, title, status string
	closedAt           *time.Time
}

var timelineChildIssues = `
	select i.key, i.title, i.status, i.closed_at
	from ` + refs.VisibleIssuesUnder("$1", "$2", "$3") + ` subtree join issues i on i.key = subtree.key
	where i.key <> $1
	order by i.closed_at is not null or i.status = 'done', i.key`

var timelineChildPlanDocuments = `
	select wanted.issue, a.id::text, a.ref_key, ` + refs.VisibleKind("artifact", "a.ref_key", "$3") + `
	from unnest($1::text[], $2::text[]) wanted(issue, selected_artifact)
	cross join lateral (
		select artifacts.id, artifacts.ref_key
		from artifacts ` + docs.ArtifactDeletionJoin + `
		where artifacts.issue_key = wanted.issue and artifacts.kind = 'doc' and artifact_deletions.deleted_at is null
		  and not exists (select from artifact_retirements r where r.artifact_id = artifacts.id)
		  and (case when wanted.selected_artifact <> '' then artifacts.id::text = wanted.selected_artifact
		            else ` + inboxsql.DocumentRolePredicate("", model.ArtifactRolePlan) + ` end)
		order by (artifacts.role = 'plan') desc nulls last, artifacts.created_at desc, artifacts.id limit 1
	) a`

func (answer *issueTimeline) readDescendantTasks(ctx context.Context, q pgx.Tx, viewer model.Viewer) error {
	caller, _, ok := core.AdmittedCallerIn(ctx)
	if !ok {
		return core.ErrNoAdmittedCaller
	}
	actor := refs.VisibilityArg(caller)
	rows, err := q.Query(ctx, timelineChildIssues, answer.IssueKey, actor, access.VisibilityArgument(viewer))
	if err != nil {
		return fmt.Errorf("read descendant issues for timeline: %w", err)
	}
	children, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (timelineChildIssue, error) {
		var child timelineChildIssue
		err := row.Scan(&child.key, &child.title, &child.status, &child.closedAt)
		return child, err
	})
	if err != nil || len(children) == 0 {
		return err
	}
	keys := make([]string, 0, len(children))
	for _, child := range children {
		keys = append(keys, child.key)
	}
	plans, err := workflowstore.IssuesPlans(ctx, q, keys)
	if err != nil {
		return err
	}
	selected := make(map[string]*workflowstore.MadePlan, len(plans))
	for issue, held := range plans {
		if plan := held.SelectedPlan(); plan != nil {
			selected[issue] = plan
		}
	}
	documents, err := readTimelineChildPlanDocuments(ctx, q, actor, keys, selected)
	if err != nil {
		return err
	}
	var addresses []string
	for _, doc := range documents {
		if !doc.readable {
			continue
		}
		for _, block := range doc.Blocks {
			if block.Type == "plan_task" {
				addresses = append(addresses, refs.BlockAddress(doc.RefKey, block.ID))
			}
		}
	}
	excluded, err := readTimelineSuppressedBlocks(ctx, q, actor, addresses, true)
	if err != nil {
		return err
	}
	generated, err := readTimelineChildGeneratedTasks(ctx, q, selected, documents)
	if err != nil {
		return err
	}
	for _, child := range children {
		tasks := timelineChildPlanTasks(child, plans[child.key], selected[child.key], documents[child.key], excluded, generated[child.key])
		for _, task := range tasks {
			if len(answer.Tasks) >= timelineTaskLimit {
				answer.OmittedTasks++
				continue
			}
			task.IssueKey, task.IssueStatus = child.key, child.status
			task.TaskStateKnown = new(false)
			if child.status == "done" {
				task.IssueClosedAt = child.closedAt
			}
			answer.Tasks = append(answer.Tasks, task)
		}
	}
	return nil
}

type timelineChildPlanDocument struct {
	documentkit.IssuePlanDocument
	readable bool
	version  int
}

func readTimelineChildPlanDocuments(ctx context.Context, q pgx.Tx, actor any, keys []string, plans map[string]*workflowstore.MadePlan) (map[string]*timelineChildPlanDocument, error) {
	selected := make([]string, len(keys))
	for i, key := range keys {
		if plan := plans[key]; plan != nil && plan.Plan.Document != nil {
			selected[i] = plan.Plan.Document.ArtifactID
		}
	}
	rows, err := q.Query(ctx, timelineChildPlanDocuments, keys, selected, actor)
	if err != nil {
		return nil, fmt.Errorf("read descendant plan documents for timeline: %w", err)
	}
	documents := make(map[string]*timelineChildPlanDocument)
	var issue string
	var doc timelineChildPlanDocument
	_, err = pgx.ForEachRow(rows, []any{&issue, &doc.ID, &doc.RefKey, &doc.readable}, func() error {
		documents[issue] = new(doc)
		return nil
	})
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(documents))
	for _, doc := range documents {
		if doc.readable {
			ids = append(ids, doc.ID)
		}
	}
	stored, err := versions.NewestTexts(ctx, q, ids)
	if err != nil {
		return nil, err
	}
	for issue, doc := range documents {
		if !doc.readable {
			continue
		}
		version, hasVersion := stored[doc.ID]
		if !hasVersion {
			delete(documents, issue)
			continue
		}
		doc.version = version.Number
		doc.Markdown, doc.Blocks, err = docs.VersionBlocks(doc.ID, version)
		if err != nil {
			return nil, err
		}
	}
	return documents, nil
}

func timelineStoredPlanTask(task workflowstore.PlanTask, label string) timelineTask {
	entry := newTimelineTask(task.ID, label, true)
	entry.planTaskKey = task.TaskKey()
	if task.Needs != nil {
		entry.Needs = append(entry.Needs, *task.Needs...)
	}
	entry.qualifiedNeeds = task.QualifiedNeeds
	return entry
}

func (answer *issueTimeline) finishTaskRoster() {
	if len(answer.Tasks) > timelineTaskLimit {
		answer.OmittedTasks += len(answer.Tasks) - timelineTaskLimit
		answer.Tasks = answer.Tasks[:timelineTaskLimit]
	}
	keys := make(map[[2]string]string)
	documents := make(map[[2]string]string)
	for _, task := range answer.Tasks {
		if !task.InPlan {
			continue
		}
		issue := cmp.Or(task.IssueKey, answer.IssueKey)
		keys[[2]string{issue, task.Key}] = task.Key
		if task.planTaskKey != "" {
			keys[[2]string{issue, task.planTaskKey}] = task.Key
		}
		if task.documentRef != "" {
			documents[[2]string{task.documentRef, task.Key}] = task.Key
		}
	}
	for i := range answer.Tasks {
		task := &answer.Tasks[i]
		issue := cmp.Or(task.IssueKey, answer.IssueKey)
		resolved := task.Needs[:0]
		add := func(targetIssue, key string) {
			if key == "" {
				return
			}
			if targetIssue != issue {
				key = targetIssue + "/" + key
			}
			if !slices.Contains(resolved, key) {
				resolved = append(resolved, key)
			}
		}
		for _, need := range task.Needs {
			if ref, ok := text.CanonicalBlockRef(need); ok {
				add(ref.IssueKey, documents[[2]string{ref.IssueKey + "/" + ref.ID, ref.Block}])
			} else {
				add(issue, keys[[2]string{issue, need}])
			}
		}
		for _, need := range task.qualifiedNeeds {
			add(need.Issue, keys[[2]string{need.Issue, need.TaskKey}])
		}
		task.Needs = resolved
	}
}
