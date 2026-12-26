package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func TestTaskRollbackRefusesASecondWriterAndAnUnpausedProject(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dsn := testpg.Clone(t, "legion_task_rollback_gate")
	st, err := store.OpenGated(ctx, dsn, pg.Gate{Project: testpg.Project}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)

	cfg := config.Config{Project: testpg.Project, PostgresDSN: dsn}
	log := quietLogger()
	hold, err := st.TakeProject(ctx, cfg.Project, store.ProjectLockOptions{IdleBound: projectIdleBound, Log: log})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hold.Release(context.WithoutCancel(ctx)) })
	ownerEpoch, err := st.PG().TakeEpoch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := PrepareTaskWorkflowRollback(ctx, cfg, log); !errors.Is(err, store.ErrProjectHeld) {
		t.Fatalf("rollback while another process holds the project = %v, want ErrProjectHeld", err)
	}
	if err := hold.Release(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := PrepareTaskWorkflowRollback(ctx, cfg, log); err == nil || !strings.Contains(err.Error(), "pause "+cfg.Project+" before") {
		t.Fatalf("rollback while the project is unpaused = %v, want a pause refusal", err)
	}
	epoch, err := store.ReadOnly(ctx, st.Pool(), "read the rollback control's leader epoch", func(ctx context.Context, tx pgx.Tx) (int64, error) {
		var epoch int64
		err := tx.QueryRow(ctx, `select epoch from leader where project=$1`, cfg.Project).Scan(&epoch)
		return epoch, err
	})
	if err != nil {
		t.Fatal(err)
	}
	if epoch != ownerEpoch.Epoch {
		t.Fatalf("a refused rollback advanced the leader epoch from %d to %d", ownerEpoch.Epoch, epoch)
	}
}

func TestTaskRollbackRefusesAnUnrepresentableGraph(t *testing.T) {
	t.Parallel()
	tasks := []dispatch.WorkflowTask{
		{ID: "first", Role: "implementer"},
		{ID: "second", Role: "implementer"},
		{ID: "check", Role: "reviewer", Needs: []string{"first"}, Attests: []string{"first"}},
	}
	plan := dispatch.WorkflowPlan{ID: "original-plan", Generation: 1, Tasks: tasks}
	imported := dispatch.TaskWorkflowImport{Plan: &dispatch.TaskImportPlan{WorkflowPlan: plan}}
	for _, task := range tasks {
		imported.Plan.Tasks = append(imported.Plan.Tasks, dispatch.TaskImportPlanTask{WorkflowTask: task})
	}
	payload, err := json.Marshal(imported)
	if err != nil {
		t.Fatal(err)
	}
	stage := store.TaskWorkflowImportStage{Imported: true, Payload: payload, Legacy: json.RawMessage(`{}`)}
	snapshot := dispatch.WorkflowSnapshot{Issue: "LEGION-209", Plan: &plan}
	if rows, err := retainedReportsForRollback(snapshot, stage); err != nil || len(rows) != 0 {
		t.Fatalf("the original selection should remain representable: %+v, %v", rows, err)
	}
	plan.Tasks[2].Needs = []string{"second"}
	if _, err := retainedReportsForRollback(snapshot, stage); err == nil || !strings.Contains(err.Error(), "remains in Dispatch") {
		t.Fatalf("the same plan ID allowed a graph with new dependency semantics: %v", err)
	}
}

func TestTaskRollbackUsesTheReceiptFromTheOriginalLaunch(t *testing.T) {
	t.Parallel()
	const issue, planID, task, attempt, session = "LEGION-209", "original-plan", "change", "original-run", "original-session"
	plan := dispatch.WorkflowPlan{ID: planID, Generation: 1, Tasks: []dispatch.WorkflowTask{{ID: task, Role: "implementer"}}}
	launch := dispatch.WorkflowLaunch{Number: 3, Session: session}
	imported := dispatch.TaskWorkflowImport{Plan: &dispatch.TaskImportPlan{WorkflowPlan: plan,
		Tasks: []dispatch.TaskImportPlanTask{{WorkflowTask: plan.Tasks[0]}}}, Attempts: []dispatch.TaskImportAttempt{{ID: attempt, Task: task,
		TeamRun: "original-team", Launches: []dispatch.TaskImportLaunch{{WorkflowLaunch: launch, BindingID: "original-binding"}}}}}
	payload, err := json.Marshal(imported)
	if err != nil {
		t.Fatal(err)
	}
	stage := store.TaskWorkflowImportStage{Imported: true, Payload: payload,
		Legacy: json.RawMessage(`{"runs":[{"claim":"original-claim","role":"implementer","run":"open","record":{"id":"original-run"}}]}`)}
	canonical := report.Receipt{ID: "original-receipt", Issue: issue, Run: attempt, Launch: 3, Session: session,
		HandoffID: "original-handoff", Status: report.Applied, Facts: report.Facts{Commit: "original-commit"}}
	snapshot := dispatch.WorkflowSnapshot{Issue: issue, Plan: &plan, Attempts: []dispatch.WorkflowAttempt{{ID: attempt, Task: task,
		TeamRun: "original-team", Launches: []dispatch.WorkflowLaunch{launch}, Decision: "pass", Report: &canonical}}}
	got, err := retainedReportsForRollback(snapshot, stage)
	if err != nil || len(got) != 1 || got[0].receipt.ID != canonical.ID || got[0].receipt.HandoffID != canonical.HandoffID ||
		got[0].receipt.Commit != canonical.Commit || got[0].launch.Claim != "original-claim" || got[0].launch.Session != session {
		t.Fatalf("rollback was not tied to the canonical receipt and original claim: %+v, %v", got, err)
	}
	canonical.Session = "replacement-session"
	if _, err := retainedReportsForRollback(snapshot, stage); err == nil || !strings.Contains(err.Error(), "does not match an original launch") {
		t.Fatalf("a report from a replacement session was accepted: %v", err)
	}
}
