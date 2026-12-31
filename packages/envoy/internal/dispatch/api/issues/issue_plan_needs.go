package issues

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

// An issue's stored qualified plan needs are the edges of the wait graph that no issue link
// records: a task of one issue's selected task-form plan that needs another issue, or a task of
// it (workflowstore.QualifiedNeedEdge). A read that answers an issue's blocked_by or blocks names
// them beside those links, in members of their own, so a build that cannot create such a need
// still shows each one stored.

// planNeedsOf answers edges as the plan needs of their waiters: each names the issue needed.
func planNeedsOf(edges []workflowstore.QualifiedNeedEdge) []model.IssuePlanNeed {
	needs := make([]model.IssuePlanNeed, len(edges))
	for index, edge := range edges {
		needs[index] = model.IssuePlanNeed{Issue: edge.Target, Task: edge.Task, Reference: edge.Reference}
	}
	return needs
}

// planNeededByOf answers edges as the needs into their targets: each names the waiting issue.
func planNeededByOf(edges []workflowstore.QualifiedNeedEdge) []model.IssuePlanNeed {
	needs := make([]model.IssuePlanNeed, len(edges))
	for index, edge := range edges {
		needs[index] = model.IssuePlanNeed{Issue: edge.Waiter, Task: edge.Task, Reference: edge.Reference}
	}
	return needs
}

// withoutUnseenPlanNeeds takes out of each list the needs whose far-end issue the caller cannot
// see, by the sight every issue key of a read answers to (hiddenIssueKeys), so a need names no
// issue the caller could not open. A nil list is one the read did not read, and stays nil. It
// reads sight once, and only for a caller who does not see every row and a need to check.
func withoutUnseenPlanNeeds(ctx context.Context, q store.Queryer, lists ...*[]model.IssuePlanNeed) error {
	if !core.ViewerHidesRows(ctx) {
		return nil
	}
	var keys []string
	for _, list := range lists {
		if list == nil {
			continue
		}
		for _, need := range *list {
			keys = append(keys, need.Issue)
		}
	}
	if len(keys) == 0 {
		return nil
	}
	hidden, err := core.HiddenIssueKeys(ctx, q, keys)
	if err != nil {
		return err
	}
	for _, list := range lists {
		if list != nil {
			*list = slices.DeleteFunc(*list, func(need model.IssuePlanNeed) bool { return hidden[need.Issue] })
		}
	}
	return nil
}

// queueChildPlanNeeds queues on batch the read of the stored qualified plan needs of children,
// one statement for them all, and answers the step that sets each child's PlanNeeds once the
// batch is sent, less the needs whose far-end issue the caller cannot see.
func queueChildPlanNeeds(ctx context.Context, q store.Queryer, batch *pgx.Batch, children []model.IssueChild) func() error {
	keys := make([]string, len(children))
	for index, child := range children {
		keys[index] = child.Key
	}
	var edges []workflowstore.QualifiedNeedEdge
	batch.Queue(workflowstore.QualifiedNeedsOfStatement, keys).Query(func(rows pgx.Rows) error {
		var err error
		edges, err = workflowstore.ScanQualifiedNeedEdges(rows)
		return err
	})
	return func() error {
		byChild := make(map[string][]workflowstore.QualifiedNeedEdge)
		for _, edge := range edges {
			byChild[edge.Waiter] = append(byChild[edge.Waiter], edge)
		}
		lists := make([]*[]model.IssuePlanNeed, 0, len(children))
		for index := range children {
			child := &children[index]
			if held := byChild[child.Key]; len(held) > 0 {
				child.PlanNeeds = planNeedsOf(held)
				lists = append(lists, &child.PlanNeeds)
			}
		}
		return withoutUnseenPlanNeeds(ctx, q, lists...)
	}
}
