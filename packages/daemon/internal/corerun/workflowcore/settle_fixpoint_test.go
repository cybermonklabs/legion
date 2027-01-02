package workflowcore_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/core/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestOneSettleMovesOnWhatItsOwnMoveMadeMovable(t *testing.T) {
	impl := []string{"implementer"}
	r := seedJoins(t, contractTask{id: "a", roles: impl}, contractTask{id: "b", needs: []string{"a"}, roles: impl})
	after := settleOnce(t, r)
	if a := after.Tasks[0]; a.State != workflow.TaskDone {
		t.Errorf("after one Settle the store holds a %s, want done: the settle's second pass finishes it", a.State)
	}
	if b := after.Tasks[1]; b.At <= 1 {
		t.Errorf("after one Settle b stands at place %d, %s, waiting for %q: want it moved on past its step in the same settle, since a's move made it movable",
			b.At, b.State, b.Wait)
	}
}

func TestOneSettleRunsAChainOfThreeToItsEnd(t *testing.T) {
	impl := []string{"implementer"}
	r := seedJoins(t, contractTask{id: "a", roles: impl}, contractTask{id: "b", needs: []string{"a"}, roles: impl},
		contractTask{id: "c", needs: []string{"b"}, roles: impl})
	after := settleOnce(t, r)
	for _, task := range after.Tasks[:2] {
		if task.State != workflow.TaskDone {
			t.Errorf("after one Settle the store holds %s %s, want done: a pass of the same settle finishes it", task.ID, task.State)
		}
	}
	if c := after.Tasks[2]; c.At <= 1 {
		t.Errorf("after one Settle c stands at place %d, %s, waiting for %q: want it moved on past its step in the same settle, since b's finish made it movable",
			c.At, c.State, c.Wait)
	}
}

func seedJoins(t *testing.T, tasks ...contractTask) *rig {
	t.Helper()
	r := newRig(t, phase.Admitted)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if err := putContractPlan(ctx, tx, true, tasks...); err != nil {
			return err
		}
		records := record.NewStore()
		for _, task := range tasks {
			head := "h" + task.id
			if err := records.SetPassedHead(ctx, tx, issueKey, 7, task.id, head); err != nil {
				return err
			}
			if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: issueKey, Role: claim.RoleImplementer, StepTask: task.id,
				StepPlace: 1, HandoffCommit: head, CompletedAt: epoch.Add(-30 * time.Minute)}); err != nil {
				return err
			}
			if err := standTask(ctx, tx, task.id, contractStep(1), record.TaskPassed); err != nil {
				return err
			}
		}
		stored, err := records.Plan(ctx, tx, issueKey, 7)
		if err != nil {
			return err
		}
		for _, task := range tasks {
			joined, ready := stored.JoinInputs(task.id)
			if !ready {
				return fmt.Errorf("the join inputs of %s are not ready with every task passed", task.id)
			}
			if err := records.SetJoinedHeads(ctx, tx, issueKey, 7, task.id, "h"+task.id, joined); err != nil {
				return err
			}
		}
		for _, task := range tasks {
			if err := standTask(ctx, tx, task.id, contractStep(1), record.TaskRunning); err != nil {
				return err
			}
			if err := waitForAttestation(ctx, tx, task.id); err != nil {
				return err
			}
		}
		return nil
	})
	before := r.load(workflow.NewSettle(0))
	if len(before.Tasks) != len(tasks) || !before.Attests {
		t.Fatalf("the store loads %s (attests %t), want %d tasks on an attesting plan: this case proves nothing", describeTasks(before), before.Attests, len(tasks))
	}
	for i, task := range before.Tasks {
		if task.ID != tasks[i].id || task.At != 1 || task.State != workflow.TaskRunning || task.Wait != workflow.WaitAttestation {
			t.Fatalf("the store loads %s, want each task at its first step, running and waiting for its attestation: this case proves nothing",
				describeTasks(before))
		}
	}
	t.Logf("loaded: %s", describeTasks(before))
	return r
}

func settleOnce(t *testing.T, r *rig) workflow.State {
	t.Helper()
	first := workflowEffects(r.apply("settle-fixpoint:1", workflow.NewSettle(0)).Effects)
	after := r.load(workflow.NewSettle(0))
	t.Logf("after one Settle: %s; effects %v", describeTasks(after), kindsOf(first))
	second := workflowEffects(r.apply("settle-fixpoint:2", workflow.NewSettle(0)).Effects)
	again := r.load(workflow.NewSettle(0))
	if describeTasks(again) != describeTasks(after) || len(second) > 0 {
		t.Errorf("a second Settle with nothing between moved %s to %s, emitting %v: want nothing, the first settle having left a fixpoint",
			describeTasks(after), describeTasks(again), kindsOf(second))
	}
	return after
}

func describeTasks(s workflow.State) string {
	var out []string
	for _, task := range s.Tasks {
		out = append(out, fmt.Sprintf("%s@%d/%d:%s/%s", task.ID, task.At, len(task.Line), task.State, task.Wait))
	}
	return strings.Join(out, " ")
}

func kindsOf(effects []workflow.Effect) []string {
	var kinds []string
	for _, f := range effects {
		kinds = append(kinds, string(f.Kind))
	}
	return kinds
}
