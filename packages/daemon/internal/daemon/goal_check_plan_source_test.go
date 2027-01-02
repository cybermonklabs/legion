package daemon

import (
	"context"
	"net/http"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

type goalSnapshotDispatch struct {
	dispatch.Client
	snapshot dispatch.WorkflowSnapshot
	err      error
}

func (d goalSnapshotDispatch) WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error) {
	return d.snapshot, d.err
}

// TestTheGoalCheckNoticeNamesThePlanTheGoalViewReads: the goal-check notice names the plan the goal
// view reads for its root. An imported root runs its plan in Dispatch, so where Dispatch selects no
// plan for it the notice says so, whatever copy the daemon keeps, and names no default task, since
// none runs. The default task is named only where Dispatch selects the default plan, or the
// daemon's own record of a root never imported holds no plan document. A read of Dispatch that
// fails, or that names no document of the plan it selects, delays no notice: the notice of a root
// never imported names the daemon's own plan and the daemon logs a warning, and the notice of an
// imported root says the plan could not be read. A root Dispatch holds no workflow for keeps the
// daemon's own plan, as the goal view does, with no warning.
func TestTheGoalCheckNoticeNamesThePlanTheGoalViewReads(t *testing.T) {
	t.Parallel()
	const (
		artifact = "0c34d00c-61b9-4844-be6c-1ef49e9b2d8f"
		selected = "5e2b9c14-7a03-4d6f-9c81-2f4a6d0b3e57"
		unread   = "outbox goal-check notice could not read the plan Dispatch selects"
	)
	reason := func(plan string) string {
		return "Run the goal check of " + goalRootA + " with skill://legion-goal-check: spec dispatch://" + goalRootA + "/spec, plan " + plan +
			", goal-check document dispatch://" + goalRootA + "/artifact/goal-check-md."
	}
	byID := func(document string, version int) string {
		return reason("`dispatch doc-read --issue " + goalRootA + " --artifact " + document + " --version " + strconv.Itoa(version) + "`")
	}
	selectedPlan := func(project, source string, document bool) dispatch.WorkflowSnapshot {
		snapshot := dispatch.WorkflowSnapshot{Issue: goalRootA, Project: project, Open: true, Status: "in_progress",
			Plan: &dispatch.WorkflowPlan{ID: "c4f1e8a2-3b57-4d90-8e16-9a2d7c5b0f31", Generation: 1, Source: source,
				Tasks: []dispatch.WorkflowTask{{ID: "build", Role: "implementer"}}},
			Tasks: []dispatch.WorkflowTaskSlot{{ID: "build", Key: "build", Role: "implementer", State: "running"}}}
		if document {
			snapshot.Plan.ArtifactID, snapshot.Plan.Version = new(selected), new(9)
		}
		return snapshot
	}
	outage := &dispatch.Error{Status: http.StatusBadGateway, Message: "the gateway answered no body"}
	missing := &dispatch.Error{Status: http.StatusNotFound, Code: "ISSUE_NOT_FOUND", Message: "no workflow"}
	for _, tc := range []struct {
		name              string
		imported, ownPlan bool
		snapshot          func(project string) dispatch.WorkflowSnapshot
		err               error
		want              string
		warned            bool
	}{
		{name: "an imported root that Dispatch selects no plan for", imported: true, ownPlan: true,
			want: reason("none (Dispatch selects no plan for " + goalRootA + ", and no task runs)")},
		{name: "an imported root with no plan of its own that Dispatch selects no plan for", imported: true,
			want: reason("none (Dispatch selects no plan for " + goalRootA + ", and no task runs)")},
		{name: "a plan Dispatch selects and names no document of", ownPlan: true,
			snapshot: func(project string) dispatch.WorkflowSnapshot { return selectedPlan(project, "owner", false) },
			want:     byID(artifact, 7), warned: true},
		{name: "a read of Dispatch that fails", ownPlan: true, err: outage, want: byID(artifact, 7), warned: true},
		{name: "a root Dispatch holds no workflow for", ownPlan: true, err: missing, want: byID(artifact, 7)},
		{name: "a read of an imported root that fails", imported: true, ownPlan: true, err: outage,
			want: reason("unknown (the daemon could not read the plan Dispatch selects for " + goalRootA + ")"), warned: true},
		{name: "the default plan Dispatch selects", ownPlan: true,
			snapshot: func(project string) dispatch.WorkflowSnapshot { return selectedPlan(project, "default", false) },
			want:     reason("the default task (no plan document)")},
		{name: "a root never imported with no plan of its own", err: missing, want: reason("the default task (no plan document)")},
		{name: "a plan document Dispatch selects for an imported root", imported: true, ownPlan: true,
			snapshot: func(project string) dispatch.WorkflowSnapshot { return selectedPlan(project, "owner", true) },
			want:     byID(selected, 9)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newGoalTimerRig(t, "", false)
			r.seedStarted(goalRootA)
			r.tx(func(ctx context.Context, tx pgx.Tx) error {
				if tc.ownPlan {
					if err := r.records.PutPlan(ctx, tx, record.PlanVersion{Issue: goalRootA, Generation: 1,
						Version: 7, ArtifactID: artifact, Source: record.PlanSourceOwner, GivenAt: r.clock.Now()}, nil, nil); err != nil {
						return err
					}
				}
				if !tc.imported {
					return nil
				}
				_, err := tx.Exec(ctx, `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy, imported_at)
					values ($1, $2, '6a0d9e4b-21c7-4f58-b3e6-8d1f0c9a2b74', 1, '[]', '{}', now())`, goalRootA, r.cfg.Project)
				return err
			})
			snapshot := dispatch.WorkflowSnapshot{Issue: goalRootA, Project: r.cfg.Project, Open: true, Status: "in_progress"}
			if tc.snapshot != nil {
				snapshot = tc.snapshot(r.cfg.Project)
			}
			var logs syncBuffer
			r.runner.log = jsonLogger(&logs)
			r.runner.dispatch = goalSnapshotDispatch{Client: r.runner.dispatch, snapshot: snapshot, err: tc.err}
			r.advance(goalHour)
			r.drainDue()
			_, _ = r.runner.drain(r.ctx, "", []record.OutboxKind{record.OutboxKindNotice})
			published := r.publisher.publications()
			if len(published) != 1 || published[0].notice.Reason != tc.want {
				t.Fatalf("the goal check published %d notices %+v, want one with the reason %q", len(published), published, tc.want)
			}
			if warned := loggedMessages(t, logs.String(), unread); (len(warned) != 0) != tc.warned {
				t.Fatalf("the notice logged %d warnings that it could not read the plan Dispatch selects, want a warning %t: %s",
					len(warned), tc.warned, logs.String())
			}
		})
	}
}
