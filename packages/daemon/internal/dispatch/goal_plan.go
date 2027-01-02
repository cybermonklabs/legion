package dispatch

import (
	"context"
	"errors"
	"fmt"
	"slices"
)

// GoalPlanSource says where the goal view of an issue takes its plan and tasks from.
type GoalPlanSource int

const (
	// GoalPlanOwn is the plan and tasks the daemon recorded itself. An issue never imported into
	// Dispatch's task workflow keeps them where Dispatch holds no workflow for it, or no route to one,
	// and where Dispatch selects a plan whose task state it does not give: a plan in the earlier
	// step-based form, or a plan none of whose tasks has a state yet.
	GoalPlanOwn GoalPlanSource = iota
	// GoalPlanSelected is the plan Dispatch selects, with a document version or as the default plan.
	GoalPlanSelected
	// GoalPlanNone is no plan and no task: Dispatch selects no plan for an issue imported into its
	// task workflow, as after an import that carried a person's wait and no plan, and no default task
	// runs for it either.
	GoalPlanNone
	// GoalPlanUnread is a plan the daemon could not read: a read that fails other than for a workflow
	// Dispatch does not hold, that names another issue, or that names no document version of the plan
	// Dispatch selects. For an issue imported into Dispatch's task workflow it is also a workflow
	// Dispatch does not hold, no Dispatch workflow reader, and a selected plan whose task state
	// Dispatch does not give: that issue has its plan and tasks in Dispatch alone, and the daemon's
	// own rows of it are the copy the import read.
	GoalPlanUnread
)

// GoalPlan is the plan the goal view reads for an issue. Snapshot is Dispatch's workflow of the
// issue where Source is GoalPlanSelected or GoalPlanNone. Reason and Cause say why the plan is
// unread: Reason is the daemon's own words, naming the issue, with no bytes of Dispatch's answer,
// and Cause is the whole cause, which can hold them.
type GoalPlan struct {
	Source   GoalPlanSource
	Snapshot WorkflowSnapshot
	Reason   string
	Cause    error
}

// ReadGoalPlan reads the plan the goal view takes for issue key of project from Dispatch through
// reader, which may be nil where the daemon has no Dispatch workflow reader. imported says whether
// the daemon imported the issue into Dispatch's task workflow (record's ImportedTaskWorkflows).
func ReadGoalPlan(ctx context.Context, reader WorkflowSnapshotReader, key, project string, imported bool) GoalPlan {
	if reader == nil {
		if imported {
			return goalPlanUnread("no Dispatch workflow reader is configured for %s, an issue imported into Dispatch's task workflow", key)
		}
		return GoalPlan{Source: GoalPlanOwn}
	}
	snapshot, err := reader.WorkflowSnapshot(ctx, key)
	if Missing(err) || !imported && NoRouteAtV2(err) {
		if imported {
			reason := fmt.Sprintf("Dispatch holds no workflow for %s, an issue imported into Dispatch's task workflow", key)
			return GoalPlan{Source: GoalPlanUnread, Reason: reason, Cause: fmt.Errorf("%s: %w", reason, err)}
		}
		return GoalPlan{Source: GoalPlanOwn}
	}
	if err != nil {
		return GoalPlan{Source: GoalPlanUnread, Reason: fmt.Sprintf("read the selected goal plan of %s: %s", key, ReadFailureDetail(err)),
			Cause: fmt.Errorf("read the selected goal plan of %s: %w", key, err)}
	}
	if snapshot.Issue != key || snapshot.Project != project {
		return goalPlanUnread("Dispatch returned another issue's goal plan for %s", key)
	}
	if imported && snapshot.Plan == nil {
		return GoalPlan{Source: GoalPlanNone, Snapshot: snapshot}
	}
	plan := snapshot.NativePlan()
	if plan == nil || len(plan.Tasks) != 0 && !slices.ContainsFunc(snapshot.Tasks, func(slot WorkflowTaskSlot) bool {
		return slot.State != ""
	}) {
		switch {
		case !imported:
			return GoalPlan{Source: GoalPlanOwn}
		case plan == nil:
			return goalPlanUnread("Dispatch selected a step-based plan for %s, an issue imported into Dispatch's task workflow", key)
		default:
			return goalPlanUnread("Dispatch omitted %d selected goal tasks for %s, an issue imported into Dispatch's task workflow", len(plan.Tasks), key)
		}
	}
	if (plan.ArtifactID == nil) != (plan.Version == nil) || plan.ArtifactID == nil && plan.Source != "default" {
		return goalPlanUnread("Dispatch did not identify the selected document version for %s", key)
	}
	return GoalPlan{Source: GoalPlanSelected, Snapshot: snapshot}
}

func goalPlanUnread(format string, args ...any) GoalPlan {
	reason := fmt.Sprintf(format, args...)
	return GoalPlan{Source: GoalPlanUnread, Reason: reason, Cause: errors.New(reason)}
}
