package daemon

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testrank"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// localWorkflowRead stands in for Dispatch's workflow read of an issue with the daemon's own copy of it, so the
// two agree: its revision is the last Dispatch change the daemon applied, its blockers the unfinished ones the
// mirror holds, and a child names the task of its parent that binds it there.
func localWorkflowRead(pool *store.Pool, records record.Store, project string) func(context.Context, string) (dispatch.WorkflowSnapshot, error) {
	return func(ctx context.Context, key string) (dispatch.WorkflowSnapshot, error) {
		var snapshot dispatch.WorkflowSnapshot
		err := store.TransactWith(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			stored, err := records.Issue(ctx, tx, key)
			if err != nil {
				return err
			}
			if stored == nil {
				return errors.New("no issue " + key)
			}
			rows, err := blockers.Load(ctx, tx, records, project, []string{key})
			if err != nil {
				return err
			}
			if rows, err = blockers.Load(ctx, tx, records, project, append([]string{key}, rows[key].Blockers...)); err != nil {
				return err
			}
			waits := blockers.Unfinished(rows, key)
			snapshot = dispatch.WorkflowSnapshot{Issue: key, Project: project, Revision: stored.LastDispatchSeq, Open: true,
				Status: stored.Status, Labeled: stored.HandedOver,
				Admission: dispatch.WorkflowAdmission{Eligible: len(waits) == 0, BlockedBy: waits},
				Plan: &dispatch.WorkflowPlan{ID: workflow.PlanID(key, stored.Generation), Generation: int64(stored.Generation),
					Source: record.PlanSourceDefault, Tasks: []dispatch.WorkflowTask{{ID: "default"}}}}
			if stored.Parent != nil {
				snapshot.Parent = &dispatch.WorkflowTaskReference{Issue: *stored.Parent, TaskKey: "default"}
			}
			return nil
		})
		return snapshot, err
	}
}

// workflowRead gives ctx admission's workflow read of every issue in the workflow, as the daemon reads before its
// admission passes (owed_pass.go readOwedTaskAdmission).
func workflowRead(t *testing.T, ctx context.Context, pool *store.Pool, records record.Store, admission *admit.Admission) context.Context {
	t.Helper()
	live, err := store.ReadOnly(ctx, pool, "read the issues the workflow read covers", func(ctx context.Context, tx pgx.Tx) ([]record.Issue, error) {
		return records.LiveIssues(ctx, tx, "LEGION")
	})
	if err != nil {
		t.Fatalf("read the live issues: %v", err)
	}
	keys := make([]string, 0, len(live))
	for _, issue := range live {
		if !record.OutOfWorkflow(issue.Status) {
			keys = append(keys, issue.Key)
		}
	}
	return admission.ReadTaskAdmission(ctx, keys)
}

// workflowPass applies an admission tick after the workflow read and pays its owed passes and rank asks with a fresh
// read, as the daemon's issue reconcile does after a move.
func (r *leftRig) workflowPass() {
	r.t.Helper()
	r.tick++
	ctx := workflowRead(r.t, pg.Worker(r.ctx, pg.ClassSupervise), r.pool, r.records, r.admission)
	if _, err := intake.ApplyFact(ctx, r.pool, "test", fmt.Sprintf("tick-%d", r.tick), intake.ControllerTick{}, r.engine, r.admission); err != nil {
		r.t.Fatalf("apply tick %d: %v", r.tick, err)
	}
	ctx = workflowRead(r.t, pg.Worker(r.ctx, pg.ClassSupervise), r.pool, r.records, r.admission)
	if err := payOwedPasses(ctx, r.pool, r.engine, r.admission); err != nil {
		r.t.Fatal(err)
	}
	if err := testrank.DrainAdmission(ctx, r.pool, r.admission, r.engine, r.admission); err != nil {
		r.t.Fatal(err)
	}
}
