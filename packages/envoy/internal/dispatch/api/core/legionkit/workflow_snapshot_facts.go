package legionkit

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func WorkflowAdmissionEligible(open, handedOver bool, status string, unmet store.UnmetBlockers) bool {
	return open && handedOver && !unmet.Hold() &&
		(status == "todo" || slices.Contains(model.IssueStatusesInFlight, status))
}

func CheckIssueAdmission(ctx context.Context, q core.Queryer, call core.IssueWriteCall, issue model.Issue) error {
	if !call.Fields.CheckAdmission {
		return nil
	}
	if call.Fields.ExpectedSeq == nil {
		return core.InputErrorf("expected_sequence", apicode.StatusWriteInput, "expected_sequence is required to check issue admission")
	}
	if !call.Writer.ProvesProjectDaemon(issue.Project) {
		return core.Errorf(apicode.StatusWriteNotPermitted, "only the issue project's daemon can check admission for a slot")
	}
	unmet, err := store.ReadUnmetBlockers(ctx, q, issue.Key)
	if err != nil {
		return err
	}
	if !WorkflowAdmissionEligible(issue.ClosedAt == nil, core.CarriesLegion(issue.Labels), issue.Status, unmet) {
		return core.Errorf(apicode.IssueChanged, "the issue no longer qualifies for admission")
	}
	return nil
}

// ReadAdmissionBlockerKeys answers the keys of the issues key is blocked by, the issues whose
// owner locks a checked admission write takes beside its own before CheckIssueAdmission reads them. It reads as the tables'
// owner, since a blocker that the caller doesn't see needs its lock too: the keys are for locks, and no answer names them.
func ReadAdmissionBlockerKeys(ctx context.Context, q core.Queryer, key string) (blockers []string, err error) {
	err = store.AsOwnerIn(ctx, q, store.OwnerWalksIssueTree, func(owner store.Queryer) error {
		rows, err := owner.Query(ctx, `select target_key from issue_links where issue_key = $1 and kind = 'blocked_by' order by target_key`, key)
		if err != nil {
			return err
		}
		blockers, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	return blockers, err
}

func readWorkflowIssueFacts(ctx context.Context, tx pgx.Tx, workflow *workflowstore.TaskWorkflow, readLifecycle bool) (report.WorkflowIssueFacts, error) {
	if _, carried := core.ViewerFrom(ctx); carried {
		var err error
		if ctx, _, err = core.SnapshotViewerOf(ctx, tx); err != nil {
			return report.WorkflowIssueFacts{}, err
		}
	}
	facts := report.WorkflowIssueFacts{Children: []report.WorkflowChildSnapshot{}, Admission: report.WorkflowAdmissionFacts{BlockedBy: []string{}}}
	var parent *string
	var unmet store.UnmetBlockers
	apart, unmetTerm := store.MayRunAsRequest(ctx, tx), `null::text[]`
	if !apart {
		unmetTerm = store.IssueUnmetBlockersOf("i.key")
	}
	if err := tx.QueryRow(ctx, `
		select i.status, exists(select 1 from unnest(i.labels) as label where `+legion.LabelSQL+`), nullif(i.rank, ''), i.parent_key,
		       `+unmetTerm+`
		from issues i where i.key = $1`, workflow.Issue).
		Scan(&facts.Status, &facts.Labeled, &facts.Admission.Rank, &parent, &unmet.Seen); err != nil {
		return report.WorkflowIssueFacts{}, err
	}
	if apart {
		var err error
		if unmet, err = store.ReadUnmetBlockers(ctx, tx, workflow.Issue); err != nil {
			return report.WorkflowIssueFacts{}, err
		}
	}
	facts.Admission.Eligible = WorkflowAdmissionEligible(workflow.Open, facts.Labeled, facts.Status, unmet)
	visible, err := core.SeenIssueKeys(ctx, tx, unmet.Seen)
	if err != nil {
		return report.WorkflowIssueFacts{}, err
	}
	facts.Admission.BlockedBy = append(facts.Admission.BlockedBy, visible...)
	if err := workflow.ReadTaskRoles(ctx, tx); err != nil {
		return report.WorkflowIssueFacts{}, err
	}
	if err := readWorkflowChildren(ctx, tx, workflow, parent, &facts); err != nil {
		return report.WorkflowIssueFacts{}, err
	}
	if readLifecycle {
		seen := core.IssueKeySeen(ctx)
		bound := facts.Parent != nil || parent != nil && !seen(*parent)
		facts.Lifecycle, err = workflowstore.ReadTaskLifecycle(ctx, tx, workflow.Issue, bound, seen)
		if err != nil {
			return report.WorkflowIssueFacts{}, err
		}
	}
	return facts, nil
}

func readWorkflowChildren(ctx context.Context, tx pgx.Tx, workflow *workflowstore.TaskWorkflow, parent *string, facts *report.WorkflowIssueFacts) error {
	var parentPlan *workflowstore.Plan
	if parent != nil {
		seen, err := core.SeenIssueKeys(ctx, tx, []string{*parent})
		if err != nil {
			return err
		}
		if len(seen) != 0 {
			parentPlan, err = workflowstore.NewestPlan(ctx, tx, *parent)
			if err != nil {
				return err
			}
		}
	}
	bindings, err := selectedWorkflowChildBindings(ctx, tx, workflow.Plan, parentPlan)
	if err != nil {
		return err
	}
	if parentPlan != nil {
		if key := bindings[parentPlan.ID][workflow.Issue]; key != "" {
			facts.Parent = &report.WorkflowParentTask{Issue: parentPlan.Issue, TaskKey: key}
		}
	}
	if !workflow.Plan.TaskForm() || len(bindings[workflow.Plan.ID]) == 0 {
		return nil
	}
	owned := bindings[workflow.Plan.ID]
	keys := make([]string, 0, len(owned))
	for child := range owned {
		keys = append(keys, child)
	}
	keys, err = core.SeenIssueKeys(ctx, tx, keys)
	if err != nil || len(keys) == 0 {
		return err
	}
	// A slot's child_closed_seq names the closure of its done child: the issue.closed event of its
	// last move to done. A write that leaves a done child done records no such event and moves
	// closed_at, so closed_at does not name the closure and the event does.
	rows, err := tx.Query(ctx, `
		select i.key, i.status, i.closed_at is null, exists(select 1 from unnest(i.labels) as label where `+legion.LabelSQL+`),
			case when i.status = 'done' then (select max(e.seq)::bigint from events e
				where e.issue_key = i.key and e.type = 'issue.closed' and e.seq <= i.last_seq) end
		from issues i where i.parent_key = $1 and i.key = any($2) order by i.key`, workflow.Issue, keys)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var child report.WorkflowChildSnapshot
		var closedSeq *int64
		if err := rows.Scan(&child.Issue, &child.Status, &child.Open, &child.Labeled, &closedSeq); err != nil {
			return err
		}
		child.TaskKey = owned[child.Issue]
		if slot := workflow.Slot(child.TaskKey); slot != nil {
			slot.Child, slot.ChildClosedSeq = &child.TaskChild, closedSeq
		}
		facts.Children = append(facts.Children, child)
	}
	return rows.Err()
}

func selectedWorkflowChildBindings(ctx context.Context, q store.Queryer, plans ...*workflowstore.Plan) (map[string]map[string]string, error) {
	ids := make([]string, 0, len(plans))
	taskKeys := make(map[string]map[string]string, len(plans))
	for _, plan := range plans {
		if !plan.TaskForm() {
			continue
		}
		ids = append(ids, plan.ID)
		taskKeys[plan.ID] = make(map[string]string, len(plan.Tasks))
		for _, task := range plan.Tasks {
			taskKeys[plan.ID][task.ID] = task.TaskKey()
		}
	}
	bindings := make(map[string]map[string]string, len(ids))
	if len(ids) == 0 {
		return bindings, nil
	}
	rows, err := q.Query(ctx, `
		select n.id, task->>'id', task->>'child_issue'
		from workflow_nodes n cross join lateral jsonb_array_elements(n.attributes->'tasks') task
		where n.kind = 'plan' and n.id = any($1) and nullif(task->>'child_issue', '') is not null`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var plan, task, child string
		if err := rows.Scan(&plan, &task, &child); err != nil {
			return nil, err
		}
		if key := taskKeys[plan][task]; key != "" {
			if bindings[plan] == nil {
				bindings[plan] = make(map[string]string)
			}
			bindings[plan][child] = key
		}
	}
	return bindings, rows.Err()
}
