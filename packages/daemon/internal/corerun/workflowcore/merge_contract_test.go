package workflowcore_test

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// contractTask is one task of a plan a case of the merge contract stores: its id, the tasks it
// needs and the role of each of its steps.
type contractTask struct {
	id    string
	needs []string
	roles []string
}

// putContractPlan writes tasks as version 1 of the plan of the issue's generation, each task waiting
// at no act, each step of its role's type (plan.BuiltinRoles; the type review for a role Legion does
// not define) and its agent named as the workflow names it (record.NameAgents). Where attests, the
// run's row says the run walks the retro beside the merge and attests its tasks, as the start of a
// run's first phase writes it on main (record.Store.MarkRunStarted); else the run has no such row
// and walks the retro, then the merge, with no attestation, as a run of the release before does.
func putContractPlan(ctx context.Context, tx pgx.Tx, attests bool, tasks ...contractTask) error {
	records, roles := record.NewStore(), plan.BuiltinRoles()
	version := record.PlanVersion{Issue: issueKey, Generation: 7, Version: 1, Source: record.PlanSourceDefault, GivenAt: epoch.Add(-time.Hour)}
	var rows []record.PlanTask
	var steps []record.PlanStep
	for _, task := range tasks {
		rows = append(rows, record.PlanTask{Issue: issueKey, Generation: 7, Task: task.id, PlanVersion: 1, BlockText: "Do " + task.id + ".",
			Needs: task.needs, State: record.TaskWaiting})
		for i, role := range task.roles {
			kind := plan.TypeReview
			if def, ok := roles[role]; ok {
				kind = def.Type
			}
			steps = append(steps, record.PlanStep{Issue: issueKey, Generation: 7, Task: task.id, Position: i + 1, Role: role, Type: kind})
		}
	}
	if err := records.PutPlan(ctx, tx, version, rows, record.NameAgents(nil, nil, nil, steps)); err != nil {
		return err
	}
	if attests {
		return records.MarkRunStarted(ctx, tx, issueKey, 7, issueKey, epoch.Add(-time.Hour), true)
	}
	return nil
}

// standTask moves task to place in state as main's engine moves a task (its moveTask's one write,
// record.Store.MoveTask), which ends the wait of the step the task stood at.
func standTask(ctx context.Context, tx pgx.Tx, task string, place record.TaskPlace, state record.TaskState) error {
	records := record.NewStore()
	id, err := recordtest.TaskOf(ctx, tx, records, issueKey, 7, task)
	if err != nil {
		return err
	}
	return records.MoveTask(ctx, tx, id, place, state)
}

// waitForAttestation writes the step of task, a running task, waiting for attestation where it
// stands, as main's engine writes that wait (its waitAttestation's one write,
// record.Store.SetStepWait).
func waitForAttestation(ctx context.Context, tx pgx.Tx, task string) error {
	since := epoch.Add(-time.Minute)
	return record.NewStore().SetStepWait(ctx, tx, issueKey, 7, task, record.StepWaitAttestation, &since)
}

// waitForVerifying stores task's step waiting for a verifying of another task since a minute
// before epoch (record.StepWaitVerifying, record.Store.SetStepWait, which admits it on a running
// task).
func waitForVerifying(ctx context.Context, tx pgx.Tx, task string) error {
	since := epoch.Add(-time.Minute)
	return record.NewStore().SetStepWait(ctx, tx, issueKey, 7, task, record.StepWaitVerifying, &since)
}

// loadedTask is what the merge contract reads of a loaded task: its id, the phase of each place of
// its line, the places of its line whose step attests, its place, its state and what its step
// waits for.
type loadedTask struct {
	id      string
	phases  []workflow.Phase
	attests []int64
	at      int64
	state   workflow.TaskState
	wait    string
}

func loadedTasks(s workflow.State) []loadedTask {
	var tasks []loadedTask
	for _, t := range s.Tasks {
		read := loadedTask{id: t.ID, at: t.At, state: t.State, wait: t.Wait}
		for i, step := range t.Line {
			read.phases = append(read.phases, step.Phase)
			if step.Attests {
				read.attests = append(read.attests, int64(i+1))
			}
		}
		tasks = append(tasks, read)
	}
	return tasks
}

// mergeContractBroken is each part of the Lean copy's MergeContract (Cores/Workflow/DoneKept.lean)
// that s breaks, naming its task, each read as the copy states it:
//   - last: a merge is the last place of its task's line;
//   - unattesting: no merge attests;
//   - notPassed: a task whose line holds a merge is not passed;
//   - noWaitAtMerge: no task whose place is a merge waits for attestation or for a verifying.
func mergeContractBroken(s workflow.State) []string {
	var broken []string
	for _, t := range s.Tasks {
		merges := false
		for i, step := range t.Line {
			if step.Phase != workflow.Merging {
				continue
			}
			merges = true
			if i+1 != len(t.Line) {
				broken = append(broken, fmt.Sprintf("last: task %s's merge stands at place %d of %d", t.ID, i+1, len(t.Line)))
			}
			if step.Attests {
				broken = append(broken, fmt.Sprintf("unattesting: task %s's merge at place %d attests", t.ID, i+1))
			}
		}
		if merges && t.State == workflow.TaskPassed {
			broken = append(broken, fmt.Sprintf("notPassed: task %s merges and is passed", t.ID))
		}
		if t.At >= 1 && t.At <= int64(len(t.Line)) && t.Line[t.At-1].Phase == workflow.Merging &&
			(t.Wait == workflow.WaitAttestation || t.Wait == workflow.WaitVerifying) {
			broken = append(broken, fmt.Sprintf("noWaitAtMerge: task %s waits for %q at its merge, place %d", t.ID, t.Wait, t.At))
		}
	}
	return broken
}

var (
	contractRetro = record.TaskPlace{Kind: record.PlaceRetro}
	contractMerge = record.TaskPlace{Kind: record.PlaceMerge}
)

func contractStep(position int) record.TaskPlace {
	return record.TaskPlace{Kind: record.PlaceStep, Position: position}
}

// The loader's contract on the tasks that merge (the Lean copy's MergeContract, which guarantee
// 7a(2) reads): each state the loader gives from the store keeps all four of its parts, and each
// case's tasks load as the case says, so no part holds of a state that holds no merge, no attesting
// step beside one, no task at a merge or no wait. Main's engine wrote the rows before the deploy,
// so each task stands and waits as main's engine writes it (standTask, waitForAttestation):
//   - a plan with one merge, on the line of the release before: the merge after the retro;
//   - two merging tasks at the merge: a plan with two tasks no task needs, one done and one at its
//     merge, where the one at its merge takes the issue's merge (record.MergingTaskOf), and whose
//     line the loader ends with the retro and the merge (linesOf);
//   - a task at its merge's gate, written as main's engine writes it: its last step passed while
//     its input waits for attestation (passed, as main writes a task that does not merge done on an
//     attesting run), then the gate opened and the task moved into its merge, then its merge taken;
//   - a step stored under the merger's role: it attests, and loads as a step, not a merge, so no
//     stored step puts a merge before the end of a line or makes a merge attest.
func TestTheLoaderKeepsTheMergeContract(t *testing.T) {
	t.Parallel()
	impl, review := workflow.Implementing, workflow.Reviewing
	pair := []string{"implementer", "reviewer"}
	stepsLine := []workflow.Phase{impl, review}
	retroLine := []workflow.Phase{impl, review, workflow.Retro, workflow.Merging}
	besideLine := []workflow.Phase{impl, review, workflow.Merging}
	type stage struct {
		name  string
		write func(ctx context.Context, tx pgx.Tx) error
		want  []loadedTask
	}
	for _, tc := range []struct {
		name    string
		attests bool
		tasks   []contractTask
		stages  []stage
	}{
		{name: "a plan with one merge", tasks: []contractTask{{id: "a", roles: pair}, {id: "b", needs: []string{"a"}, roles: pair}},
			stages: []stage{{name: "its task at its merge", write: func(ctx context.Context, tx pgx.Tx) error {
				if err := standTask(ctx, tx, "a", contractStep(2), record.TaskDone); err != nil {
					return err
				}
				return standTask(ctx, tx, "b", contractMerge, record.TaskRunning)
			}, want: []loadedTask{
				{id: "a", phases: stepsLine, attests: []int64{2}, at: 2, state: workflow.TaskDone},
				{id: "b", phases: retroLine, attests: []int64{2}, at: 4, state: workflow.TaskRunning},
			}}}},
		{name: "two merging tasks at the merge",
			tasks: []contractTask{{id: "a", roles: pair}, {id: "b", roles: pair}},
			stages: []stage{{name: "one done and one at its merge", write: func(ctx context.Context, tx pgx.Tx) error {
				if err := standTask(ctx, tx, "a", contractStep(2), record.TaskDone); err != nil {
					return err
				}
				return standTask(ctx, tx, "b", contractMerge, record.TaskRunning)
			}, want: []loadedTask{
				{id: "a", phases: stepsLine, attests: []int64{2}, at: 2, state: workflow.TaskDone},
				{id: "b", phases: retroLine, attests: []int64{2}, at: 4, state: workflow.TaskRunning},
			}}}},
		{name: "a task at its merge's gate", attests: true,
			tasks: []contractTask{{id: "a", roles: pair}, {id: "m", needs: []string{"a"}, roles: pair}},
			stages: []stage{
				{name: "its step passed while its input waits for attestation", write: func(ctx context.Context, tx pgx.Tx) error {
					if err := standTask(ctx, tx, "a", contractStep(2), record.TaskPassed); err != nil {
						return err
					}
					if err := standTask(ctx, tx, "m", contractStep(2), record.TaskRunning); err != nil {
						return err
					}
					return waitForAttestation(ctx, tx, "m")
				}, want: []loadedTask{
					{id: "a", phases: stepsLine, attests: []int64{2}, at: 2, state: workflow.TaskPassed},
					{id: "m", phases: besideLine, attests: []int64{2}, at: 2, state: workflow.TaskRunning, wait: workflow.WaitAttestation},
				}},
				// The refusal of a verifying wait is at a merge alone: at a step place the wait loads.
				{name: "its step held for a verifying while its input waits", write: func(ctx context.Context, tx pgx.Tx) error {
					return waitForVerifying(ctx, tx, "m")
				}, want: []loadedTask{
					{id: "a", phases: stepsLine, attests: []int64{2}, at: 2, state: workflow.TaskPassed},
					{id: "m", phases: besideLine, attests: []int64{2}, at: 2, state: workflow.TaskRunning, wait: workflow.WaitVerifying},
				}},
				{name: "its gate opened and it moved into its merge", write: func(ctx context.Context, tx pgx.Tx) error {
					if err := standTask(ctx, tx, "a", contractStep(2), record.TaskDone); err != nil {
						return err
					}
					return standTask(ctx, tx, "m", contractMerge, record.TaskRunning)
				}, want: []loadedTask{
					{id: "a", phases: stepsLine, attests: []int64{2}, at: 2, state: workflow.TaskDone},
					{id: "m", phases: besideLine, attests: []int64{2}, at: 3, state: workflow.TaskRunning},
				}},
				{name: "its merge taken", write: func(ctx context.Context, tx pgx.Tx) error {
					return standTask(ctx, tx, "m", contractMerge, record.TaskDone)
				}, want: []loadedTask{
					{id: "a", phases: stepsLine, attests: []int64{2}, at: 2, state: workflow.TaskDone},
					{id: "m", phases: besideLine, attests: []int64{2}, at: 3, state: workflow.TaskDone},
				}},
			}},
		{name: "a step stored under the merger's role", tasks: []contractTask{{id: "x", roles: []string{"merger", "implementer"}}},
			stages: []stage{{name: "its task at that step", write: func(ctx context.Context, tx pgx.Tx) error {
				return standTask(ctx, tx, "x", contractStep(1), record.TaskRunning)
			}, want: []loadedTask{
				{id: "x", phases: []workflow.Phase{workflow.StepPhase, impl, workflow.Retro, workflow.Merging}, attests: []int64{1}, at: 1,
					state: workflow.TaskRunning},
			}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, phase.Admitted)
			r.write(func(ctx context.Context, tx pgx.Tx) error { return putContractPlan(ctx, tx, tc.attests, tc.tasks...) })
			for _, st := range tc.stages {
				r.write(st.write)
				s := r.load(workflow.Event{})
				if got := loadedTasks(s); !reflect.DeepEqual(got, st.want) {
					t.Errorf("%s: the tasks load as %+v, want %+v: this case proves nothing", st.name, got, st.want)
				}
				if broken := mergeContractBroken(s); len(broken) > 0 {
					t.Errorf("%s: the loaded state breaks the merge contract: %s", st.name, strings.Join(broken, "; "))
				}
			}
		})
	}
}

// A plan with a stored need is loaded, whatever number of its tasks no task needs. The case is a
// plan of three tasks, a needing c, b needing nothing, and c done, so a and b are two tasks that no
// task needs; intake refuses it today (plan.Supported), so it is written to its rows directly, as
// the work that makes several such tasks legal will store one. A plan of one task, which needs
// none, is loaded too: the control.
func TestTheLoaderLoadsAPlanWhoseNeedsAreRecorded(t *testing.T) {
	t.Parallel()
	pair := []string{"implementer", "reviewer"}
	for _, tc := range []struct {
		name  string
		tasks []contractTask
		stand map[string]record.TaskState
	}{
		{name: "two tasks that no task needs, with the plan's needs recorded",
			tasks: []contractTask{{id: "a", needs: []string{"c"}, roles: pair}, {id: "b", roles: pair}, {id: "c", roles: pair}},
			stand: map[string]record.TaskState{"c": record.TaskDone, "a": record.TaskRunning, "b": record.TaskRunning}},
		{name: "control: a plan of one task",
			tasks: []contractTask{{id: "a", roles: pair}},
			stand: map[string]record.TaskState{"a": record.TaskRunning}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, phase.Admitted)
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				return putContractPlan(ctx, tx, false, tc.tasks...)
			})
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				for _, task := range tc.tasks {
					if err := standTask(ctx, tx, task.id, contractStep(2), tc.stand[task.id]); err != nil {
						return err
					}
				}
				return nil
			})
			issue, refused := r.loadRefused(workflow.Event{})
			if refused != nil || issue.Hold != nil {
				t.Fatalf("the load of %s = %v, the issue %s (hold %+v), want it loaded and not held", tc.name, refused, issue.Phase, issue.Hold)
			}
		})
	}
}

// A stored row that breaks a part of the merge contract the record can hold, a task that merges
// stored passed or a task stored waiting for attestation or for a verifying at its merge, is
// refused at the load, naming the task, so the runner applies no event of the issue: the core never
// steps from a state guarantee 7a(2) does not read. Neither main's engine nor the core writes any
// such row (TestTheLoaderKeepsTheMergeContract loads each row main's engine writes on the way to a
// merge; the core holds for a verifying only a passed task or one that waits for its attestation).
// Each case first reads its row in the record, so a refusal for another cause proves
// nothing.
func TestTheLoaderRefusesAStateThatBreaksTheMergeContract(t *testing.T) {
	t.Parallel()
	pair := []string{"implementer", "reviewer"}
	for _, tc := range []struct {
		name    string
		write   func(ctx context.Context, tx pgx.Tx) error
		planted string
		want    string
	}{
		{name: "a task that merges stored passed", write: func(ctx context.Context, tx pgx.Tx) error {
			if err := standTask(ctx, tx, "a", contractStep(2), record.TaskDone); err != nil {
				return err
			}
			return standTask(ctx, tx, "b", contractStep(2), record.TaskPassed)
		}, planted: `state = 'passed' and running_kind = 'step' and position = 2`, want: "task b merges and is stored passed"},
		{name: "a task stored waiting for attestation at its merge", write: func(ctx context.Context, tx pgx.Tx) error {
			if err := standTask(ctx, tx, "a", contractStep(2), record.TaskDone); err != nil {
				return err
			}
			if err := standTask(ctx, tx, "b", contractMerge, record.TaskRunning); err != nil {
				return err
			}
			return waitForAttestation(ctx, tx, "b")
		}, planted: `state = 'running' and running_kind = 'merge' and step_wait = 'attestation'`,
			want: "task b is stored waiting for attestation at its merge"},
		{name: "a task stored waiting for a verifying at its merge", write: func(ctx context.Context, tx pgx.Tx) error {
			if err := standTask(ctx, tx, "a", contractStep(2), record.TaskDone); err != nil {
				return err
			}
			if err := standTask(ctx, tx, "b", contractMerge, record.TaskRunning); err != nil {
				return err
			}
			return waitForVerifying(ctx, tx, "b")
		}, planted: `state = 'running' and running_kind = 'merge' and step_wait = 'verifying'`,
			want: "task b is stored waiting for a verifying at its merge"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, phase.Admitted)
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				if err := putContractPlan(ctx, tx, true, contractTask{id: "a", roles: pair}, contractTask{id: "b", needs: []string{"a"}, roles: pair}); err != nil {
					return err
				}
				return tc.write(ctx, tx)
			})
			if n := r.count(`select count(*) from plan_tasks where issue = $1 and generation = 7 and task = 'b' and `+tc.planted, issueKey); n != 1 {
				t.Fatalf("tasks b stored with %s = %d, want 1: this case proves nothing", tc.planted, n)
			}
			var loaded workflow.State
			var refused error
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				kept, err := keptOf(ctx, tx)
				if err != nil {
					return err
				}
				loaded, refused = r.adapter().Load(ctx, tx, issueKey, workflow.Event{}, kept)
				return nil
			})
			if refused == nil || !strings.Contains(refused.Error(), tc.want) {
				t.Fatalf("the load answers %v, want a refusal naming %q; the state it gives breaks the merge contract: %s", refused, tc.want,
					strings.Join(mergeContractBroken(loaded), "; "))
			}
			const key = "load:merge-contract"
			_, err := r.runner().Apply(t.Context(), issueKey, key, workflowcore.Event(issueKey, workflow.Event{}))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("the apply of an event over the stored row answers %v, want a refusal of the load naming %q", err, tc.want)
			}
			if n := r.count(`select count(*) from core_events where core = $1 and subject = $2 and key = $3`, workflowcore.Name, issueKey, key); n != 0 {
				t.Errorf("the refused event was spent (%d events), want none", n)
			}
		})
	}
}
