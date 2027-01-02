package daemon

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/core/taskgraph"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/experiment"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func (w *workflowRuntime) carryImportedChildWait(ctx context.Context, issue string, stage store.TaskWorkflowImportStage,
	source legacyTaskWorkflow, input *dispatch.TaskWorkflowImport,
) error {
	if input.Plan != nil || input.PersonWait != nil {
		return nil
	}
	open, err := importedOpenChildren(ctx, w.pool, issue)
	if err != nil || len(open) == 0 {
		return err
	}
	snapshots, ok := w.dispatch.(dispatch.TaskPlanClient)
	if !ok {
		return fmt.Errorf("the workflow of %s is unavailable to carry its wait on its open children", issue)
	}
	snapshot, err := snapshots.WorkflowSnapshot(ctx, issue)
	if err != nil {
		return fmt.Errorf("read the workflow of %s before it carries its wait on its open children: %w", issue, err)
	}
	if origin := snapshot.OpeningGitHubReference; origin != nil && origin.Kind != "issue" && snapshot.OpeningPullRequest == nil {
		return nil
	}
	assigned := experiment.GroupOf(source.Experiments)
	group := assigned.Plan
	if group == string(config.PlanGroupOwnerAlone) && !assigned.OwnerAlone() {
		group = ""
	}
	group = cmp.Or(group, string(config.PlanGroupOwner))
	ownerAlone := group == string(config.PlanGroupOwnerAlone)
	graph := taskgraph.DefaultGraph(w.defaultTaskRoles, ownerAlone, snapshot.OpeningPullRequest != nil)
	if len(graph) == 0 || !ownerAlone && config.DefaultTaskAttestationError(graph) != nil {
		return nil
	}
	plan := dispatch.TaskImportPlan{WorkflowPlan: dispatch.WorkflowPlan{
		ID: importUUID(stage.ID, "plan"), Generation: max(stage.Generation, 1), Source: record.PlanSourceDefault, Group: group,
	}}
	held := make([]string, 0, len(open))
	for _, child := range open {
		id := "child-" + strings.ToLower(child)
		held = append(held, id)
		plan.Tasks = append(plan.Tasks, dispatch.TaskImportPlanTask{WorkflowTask: dispatch.WorkflowTask{
			ID: id, Role: string(claim.RoleImplementer), Needs: []string{}, ChildIssue: child, Merges: new(false),
		}})
	}
	for _, task := range defaultTaskDefinitions(graph, snapshot.OpeningPullRequest) {
		if len(task.Needs) == 0 {
			task.Needs = slices.Clone(held)
		}
		plan.Tasks = append(plan.Tasks, dispatch.TaskImportPlanTask{WorkflowTask: task})
	}
	input.Plan = &plan
	return nil
}

func importedOpenChildren(ctx context.Context, pool *store.Pool, issue string) ([]string, error) {
	records := record.NewStore()
	return store.ReadOnly(ctx, pool, "read the open children that hold an imported parent", func(ctx context.Context, tx pgx.Tx) ([]string, error) {
		parent, err := records.Issue(ctx, tx, issue)
		if err != nil || parent == nil || parent.Phase != phase.Admitted || !record.InWorkflow(*parent) {
			return nil, err
		}
		children, err := records.DispatchChildren(ctx, tx, []string{issue})
		if err != nil {
			return nil, err
		}
		waits, err := record.OpenChildWaits(ctx, tx, records, parent.Project, []record.Issue{*parent}, children, nil)
		if err != nil {
			return nil, err
		}
		_ = waits
		rows, err := tx.Query(ctx, `select key from dispatch_issues where parent = $1`, issue)
		if err != nil {
			return nil, err
		}
		open, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return nil, err
		}
		slices.Sort(open)
		return open, nil
	})
}

func defaultTaskDefinitions(graph []taskgraph.Task, opening *report.ResultPullRequest) []dispatch.WorkflowTask {
	tasks := make([]dispatch.WorkflowTask, 0, len(graph))
	for _, task := range graph {
		definition := dispatch.WorkflowTask{
			ID: task.ID, Role: task.Role.Name, Type: task.Role.Type, Agent: task.Role.Agent, Model: task.Role.Model,
			Needs: append([]string{}, task.Needs...), Attests: task.Attests,
		}
		if task.MergeOpeningPull {
			definition.Repository = opening.Repository
			definition.PullRequest = opening.Number
			definition.Merges = new(true)
		}
		tasks = append(tasks, definition)
	}
	return tasks
}
