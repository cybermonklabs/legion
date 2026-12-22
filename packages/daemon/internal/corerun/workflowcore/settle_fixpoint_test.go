package workflowcore_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// One Settle, as the engine applies it to each issue a fact wrote (Events.Settle), finishes in that
// settle what its own moves made movable, on the daemon's runner over a real store. The attesting
// plan holds a, which implements and waits for its attestation at its only step, and b, which needs
// a and merges, likewise waiting at its step; each one's row is completed, and the record holds the
// answer of the read of each one's head for the inputs it needs once a passes (a passed, went back
// and stands again at the same head). The settle's first pass moves a past its step; its second
// makes a done and, b's read standing for the inputs it needs now, moves b on into its merge. The
// loader names the inputs b's read compared, so that read stands in the second pass, though a was
// running when the issue loaded: a loader that named them only where they are the inputs at load
// would leave b's read unknown, and the settle would return b to its implementer as unreadable.
func TestOneSettleMovesOnWhatItsOwnMoveMadeMovable(t *testing.T) {
	impl := []string{"implementer"}
	r := seedReads(t, readComparedBeside, contractTask{id: "a", roles: impl}, contractTask{id: "b", needs: []string{"a"}, roles: impl})
	after := settleOnce(t, r)
	if a := after.Tasks[0]; a.State != workflow.TaskDone {
		t.Errorf("after one Settle the store holds a %s, want done: the settle's second pass finishes it", a.State)
	}
	if b := after.Tasks[1]; b.At <= 1 {
		t.Errorf("after one Settle b stands at place %d, %s, waiting for %q: want it moved on past its step in the same settle, since a's move made it movable and its read stands",
			b.At, b.State, b.Wait)
	}
}

func TestCarriedBranchCIReleasesTheIntegrationTask(t *testing.T) {
	impl := []string{"implementer"}
	r := seedReads(t, readComparedBeside, contractTask{id: "a", roles: impl}, contractTask{id: "b", needs: []string{"a"}, roles: impl})
	pushedAt := epoch.Add(-time.Minute)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if err := standTask(ctx, tx, "a", contractStep(1), record.TaskPassed); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update plan_tasks set ci_branch_head = 'h' || task, ci_branch_pushed_at = $2
			where issue = $1 and generation = 7`, issueKey, pushedAt); err != nil {
			return err
		}
		records := record.NewStore()
		_, err := records.PutCheckSet(ctx, tx, issueKey, "sjawhar/legion", "hb", []string{}, 1)
		return err
	})
	r.carryIntoNextGeneration()
	r.apply("carried-branch-unread", workflow.NewSettle(0))
	before := r.load(workflow.NewSettle(0))
	if a, b := before.Tasks[0], before.Tasks[1]; a.PullHead != "" || a.State != workflow.TaskPassed || b.At != 1 {
		t.Fatalf("without CI's result the carried branch-only input must stay passed and hold integration: %s; pull head %q", describeTasks(before), a.PullHead)
	}
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		if _, err := records.PutCheckSet(ctx, tx, issueKey, "sjawhar/legion", "ha", []string{"unit"}, 2); err != nil {
			return err
		}
		_, err := records.PutCheckState(ctx, tx, record.HeldCheckState{
			Issue: issueKey, Repo: "sjawhar/legion", Head: "ha", Check: "unit", State: "yes", CICase: "success", Seq: 2,
		})
		return err
	})
	r.apply("carried-branch-passed", workflow.NewSettle(0))
	after := r.load(workflow.NewSettle(0))
	if a, b := after.Tasks[0], after.Tasks[1]; !a.BranchHeadKnown || a.BranchHead != "ha" || a.State != workflow.TaskDone || b.At <= 1 {
		t.Fatalf("the passing CI state did not finish a and release integration: %s; branch head %q known %t", describeTasks(after), a.BranchHead, a.BranchHeadKnown)
	}
	if got := r.rows(`select task from plan_tasks where issue = $1 and generation = 8 and task = 'a'
		and ci_branch_pushed_at = (select ci_branch_pushed_at from plan_tasks where issue = $1 and generation = 7 and task = 'a')`, issueKey); !slices.Equal(got, []string{"a"}) {
		t.Fatalf("the carried head lost its GitHub ordering clock: %v", got)
	}
}

// A digest-only read, as a daemon that reads only the digest writes it (its answer's inputs beside
// the task's own head and the digest), stands for the inputs it found once a pass of the same settle
// makes them current. b has no run at its place (a task a re-admission carried into the generation),
// so a read that stood unknown would return it to its implementer as unreadable (returnLacking); the
// loader names the inputs its answer found, whose digest is the read's, and the settle moves b on as
// a daemon that reads its digest live would. Control: a digest of other inputs names none, and the
// settle returns b to its implementer.
func TestOneSettleMovesOnACarriedTaskWhoseDigestOnlyReadStands(t *testing.T) {
	impl := []string{"implementer"}
	for _, c := range []struct {
		name     string
		write    readWriter
		returned bool
	}{
		{"digest of the inputs found", readDigestOnly, false},
		{"control: digest of other inputs", readDigestOfOthers, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := seedReads(t, c.write, contractTask{id: "a", roles: impl}, contractTask{id: "b", needs: []string{"a"}, roles: impl})
			effects := workflowEffects(r.apply("settle-fixpoint:1", workflow.NewSettle(0)).Effects)
			after := r.load(workflow.NewSettle(0))
			t.Logf("after one Settle: %s; effects %v", describeTasks(after), kindsOf(effects))
			owed := slices.ContainsFunc(effects, func(f workflow.Effect) bool {
				return f.Kind == workflow.EffectOweTask && f.Owe.Task == "b" && f.Owe.Role == "implementer"
			})
			a, b := after.Tasks[0], after.Tasks[1]
			if a.State != workflow.TaskDone {
				t.Fatalf("after one Settle the store holds a %s, want done: the settle's second pass finishes it", a.State)
			}
			// b merges: where its read stands the settle moves it past its step into its merge (the merger's
			// start is owed, not the implementer's); a returned b stays at its step, owed to its implementer.
			if moved := b.At > 1; moved == c.returned || owed != c.returned {
				t.Errorf("after one Settle b stands at place %d, %s (owed to its implementer %t); want returned %t",
					b.At, b.State, owed, c.returned)
			}
		})
	}
}

// One Settle runs a chain of three to its end, where main's settle stalls: main runs one pass, and
// the runner applies it twice for this one Settle (the event's step and the fact's settle,
// Events.Settle), which leaves b passed and c waiting at its step. a, b and c each implement and wait
// for their attestation at their step, b needing a and c needing b (c merges), each row completed and
// each read standing for the inputs its task needs once its needs pass. The settle moves a on, makes
// a done and moves b on, makes b done and moves c on into its merge, each a pass.
func TestOneSettleRunsAChainOfThreeToItsEnd(t *testing.T) {
	impl := []string{"implementer"}
	r := seedReads(t, readComparedBeside, contractTask{id: "a", roles: impl}, contractTask{id: "b", needs: []string{"a"}, roles: impl},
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

// readWriter is the joined inputs a read of task id's head h<id> leaves, read being the inputs it
// compared, which its answer found.
type readWriter func(id string, read map[string]string) map[string]string

// readAnswer is the answer's inputs: those found, beside the head the read covered (head:<id>).
func readAnswer(id string, read map[string]string) map[string]string {
	joined := map[string]string{record.HeadReadKey(id): "h" + id}
	for key, head := range read {
		joined[key] = head
	}
	return joined
}

// readComparedBeside writes a read as the engine writes it (workflow's attestationJoined): the
// answer, the digest (read:<id>) and the compared inputs themselves (read:<id>.compared).
func readComparedBeside(id string, read map[string]string) map[string]string {
	joined := readDigestOnly(id, read)
	compared, _ := json.Marshal(read)
	joined["read:"+id+".compared"] = string(compared)
	return joined
}

// readDigestOnly writes a read as a daemon that reads only the digest writes it: the answer and the
// digest.
func readDigestOnly(id string, read map[string]string) map[string]string {
	joined := readAnswer(id, read)
	joined[record.ReadInputsKey(id)] = record.ReadInputsDigest(read)
	return joined
}

// readDigestOfOthers is readDigestOnly with the digest of other inputs, where the task needs any.
func readDigestOfOthers(id string, read map[string]string) map[string]string {
	joined := readAnswer(id, read)
	others := map[string]string{}
	for key := range read {
		others[key] = "h-other"
	}
	joined[record.ReadInputsKey(id)] = record.ReadInputsDigest(others)
	return joined
}

// seedReads seeds the attesting plan of tasks, each running at its first step and waiting for its
// attestation, its implementer's row completed at its own head h<id>, and no run of it; the joined
// inputs of each are what write leaves for the read of its head for the inputs it needs while every
// task stands passed. It fails the test unless the store loads those tasks so, the first one's read
// standing.
func seedReads(t *testing.T, write readWriter, tasks ...contractTask) *rig {
	t.Helper()
	r := newRig(t, phase.Admitted, nil)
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
			read, ready := stored.ReadInputs(task.id, nil)
			if !ready {
				return fmt.Errorf("the read inputs of %s are not ready with every task passed", task.id)
			}
			if err := records.SetJoinedHeads(ctx, tx, issueKey, 7, task.id, "h"+task.id, write(task.id, read)); err != nil {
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
		if task.ID != tasks[i].id || task.At != 1 || task.State != workflow.TaskRunning || task.Wait != workflow.WaitAttestation || i == 0 && !task.ReadComparedKnown {
			t.Fatalf("the store loads %s, want each task at its first step, running and waiting for its attestation, the first one's read standing: this case proves nothing",
				describeTasks(before))
		}
	}
	t.Logf("loaded: %s", describeTasks(before))
	return r
}

// settleOnce applies one Settle to the rig's issue and returns the state the store then loads, and
// fails the test unless a second Settle with nothing between moves nothing and emits nothing.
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

// describeTasks is each task of s as id@place/places:state/wait.
func describeTasks(s workflow.State) string {
	var out []string
	for _, task := range s.Tasks {
		out = append(out, fmt.Sprintf("%s@%d/%d:%s/%s", task.ID, task.At, len(task.Line), task.State, task.Wait))
	}
	return strings.Join(out, " ")
}

// kindsOf is the kind of each effect, in order.
func kindsOf(effects []workflow.Effect) []string {
	var kinds []string
	for _, f := range effects {
		kinds = append(kinds, string(f.Kind))
	}
	return kinds
}
