package workflowcore_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

type contractTask struct {
	id    string
	needs []string
	roles []string
}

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

func standTask(ctx context.Context, tx pgx.Tx, task string, place record.TaskPlace, state record.TaskState) error {
	records := record.NewStore()
	stored, err := records.Plan(ctx, tx, issueKey, 7)
	if err != nil {
		return err
	}
	row, ok := stored.TaskOf(task)
	if !ok {
		return fmt.Errorf("the fixture plan holds no task %q", task)
	}
	want := record.PlanTask{Issue: issueKey, Generation: 7, Task: task, Place: place, State: record.TaskRunning, PassedHead: row.PassedHead}
	if row.State == record.TaskWaiting && row.JoinsNeeds(issueKey) {
		want.JoinedHead = "head-" + task
	}
	tasks := []record.PlanTask{want}
	if err := recordtest.PutTasks(ctx, tx, records, epoch.Add(-time.Hour), tasks); err != nil {
		return err
	}
	if state != record.TaskRunning {
		return records.MoveTask(ctx, tx, tasks[0].ID, place, state)
	}
	return nil
}

func putContractTasks(ctx context.Context, tx pgx.Tx, tasks ...record.PlanTask) error {
	for i := range tasks {
		tasks[i].Issue, tasks[i].Generation = issueKey, 7
	}
	return recordtest.PutTasks(ctx, tx, record.NewStore(), epoch.Add(-time.Hour), tasks)
}

func waitForAttestation(ctx context.Context, tx pgx.Tx, task string) error {
	since := epoch.Add(-time.Minute)
	return record.NewStore().SetStepWait(ctx, tx, issueKey, 7, task, record.StepWaitAttestation, &since)
}

func waitForVerifying(ctx context.Context, tx pgx.Tx, task string) error {
	since := epoch.Add(-time.Minute)
	return record.NewStore().SetStepWait(ctx, tx, issueKey, 7, task, record.StepWaitVerifying, &since)
}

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
				return putContractTasks(ctx, tx,
					record.PlanTask{Task: "a", Place: contractStep(2), State: record.TaskDone},
					record.PlanTask{Task: "b", Place: contractMerge, State: record.TaskRunning})
			}, want: []loadedTask{
				{id: "a", phases: stepsLine, attests: []int64{2}, at: 2, state: workflow.TaskDone},
				{id: "b", phases: retroLine, attests: []int64{2}, at: 4, state: workflow.TaskRunning},
			}}}},
		{name: "two merging tasks at the merge",
			tasks: []contractTask{{id: "a", roles: pair}, {id: "b", roles: pair}},
			stages: []stage{{name: "one done and one at its merge", write: func(ctx context.Context, tx pgx.Tx) error {
				return putContractTasks(ctx, tx,
					record.PlanTask{Task: "a", Place: contractStep(2), State: record.TaskDone},
					record.PlanTask{Task: "b", Place: contractMerge, State: record.TaskRunning})
			}, want: []loadedTask{
				{id: "a", phases: stepsLine, attests: []int64{2}, at: 2, state: workflow.TaskDone},
				{id: "b", phases: retroLine, attests: []int64{2}, at: 4, state: workflow.TaskRunning},
			}}}},
		{name: "a task at its merge's gate", attests: true,
			tasks: []contractTask{{id: "a", roles: pair}, {id: "m", needs: []string{"a"}, roles: pair}},
			stages: []stage{
				{name: "its step passed while its input waits for attestation", write: func(ctx context.Context, tx pgx.Tx) error {
					if err := putContractTasks(ctx, tx,
						record.PlanTask{Task: "a", Place: contractStep(2), State: record.TaskPassed, PassedHead: "head-a"},
						record.PlanTask{Task: "m", Place: contractStep(2), State: record.TaskRunning, PassedHead: "head-m"}); err != nil {
						return err
					}
					return waitForAttestation(ctx, tx, "m")
				}, want: []loadedTask{
					{id: "a", phases: stepsLine, attests: []int64{2}, at: 2, state: workflow.TaskPassed},
					{id: "m", phases: besideLine, attests: []int64{2}, at: 2, state: workflow.TaskRunning, wait: workflow.WaitAttestation},
				}},
				{name: "its step held for a verifying while its input waits", write: func(ctx context.Context, tx pgx.Tx) error {
					return waitForVerifying(ctx, tx, "m")
				}, want: []loadedTask{
					{id: "a", phases: stepsLine, attests: []int64{2}, at: 2, state: workflow.TaskPassed},
					{id: "m", phases: besideLine, attests: []int64{2}, at: 2, state: workflow.TaskRunning, wait: workflow.WaitVerifying},
				}},
				{name: "its gate opened and it moved into its merge", write: func(ctx context.Context, tx pgx.Tx) error {
					return putContractTasks(ctx, tx,
						record.PlanTask{Task: "a", Place: contractStep(2), State: record.TaskDone},
						record.PlanTask{Task: "m", Place: contractMerge, State: record.TaskRunning})
				}, want: []loadedTask{
					{id: "a", phases: stepsLine, attests: []int64{2}, at: 2, state: workflow.TaskDone},
					{id: "m", phases: besideLine, attests: []int64{2}, at: 3, state: workflow.TaskRunning},
				}},
				{name: "its merge taken", write: func(ctx context.Context, tx pgx.Tx) error {
					return putContractTasks(ctx, tx, record.PlanTask{Task: "m", Place: contractMerge, State: record.TaskDone})
				}, want: []loadedTask{
					{id: "a", phases: stepsLine, attests: []int64{2}, at: 2, state: workflow.TaskDone},
					{id: "m", phases: besideLine, attests: []int64{2}, at: 3, state: workflow.TaskDone},
				}},
			}},
		{name: "a step stored under the merger's role", tasks: []contractTask{{id: "x", roles: []string{"merger", "implementer"}}},
			stages: []stage{{name: "its task at that step", write: func(ctx context.Context, tx pgx.Tx) error {
				return putContractTasks(ctx, tx, record.PlanTask{Task: "x", Place: contractStep(1), State: record.TaskRunning})
			}, want: []loadedTask{
				{id: "x", phases: []workflow.Phase{workflow.StepPhase, impl, workflow.Retro, workflow.Merging}, attests: []int64{1}, at: 1,
					state: workflow.TaskRunning},
			}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, phase.Admitted, nil)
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

func TestTheLoaderRefusesAPlanOfTwoSinks(t *testing.T) {
	t.Parallel()
	pair := []string{"implementer", "reviewer"}
	r := newRig(t, phase.Admitted, nil)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		return putContractPlan(ctx, tx, false, contractTask{id: "a", roles: pair}, contractTask{id: "b", roles: pair})
	})
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		return putContractTasks(ctx, tx,
			record.PlanTask{Task: "a", Place: contractStep(2), State: record.TaskRunning},
			record.PlanTask{Task: "b", Place: contractStep(2), State: record.TaskRunning})
	})
	issue, refused := r.loadRefused(workflow.Event{})
	var held *corerun.HeldSubject
	if !errors.As(refused, &held) || !strings.Contains(held.Words, "Version 1 of the plan of "+issueKey) {
		t.Fatalf("the load of a plan of two tasks with no needs recorded = %v, want the hold's words naming version 1", refused)
	}
	if issue.Phase != phase.Held || issue.Hold == nil || issue.Hold.Reason != record.HoldPlanSinks || issue.Hold.From != phase.Reviewing {
		t.Fatalf("the issue after the refused load stands %s (hold %+v), want held from reviewing for its plan", issue.Phase, issue.Hold)
	}
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		return putContractTasks(ctx, tx,
			record.PlanTask{Task: "a", Place: contractStep(2), State: record.TaskDone},
			record.PlanTask{Task: "b", Place: contractStep(2), State: record.TaskDone})
	})
	issue, refused = r.loadRefused(workflow.Event{})
	if !errors.As(refused, &held) || issue.Phase != phase.Held || issue.Hold == nil || issue.Hold.Reason != record.HoldPlanSinks ||
		issue.Hold.From != phase.Merging {
		t.Fatalf("the load of the plan with every task done and no merge taken = %v, the issue %s (hold %+v), want it refused, held from merging",
			refused, issue.Phase, issue.Hold)
	}
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		stood, err := record.NewStore().Issue(ctx, tx, issueKey)
		if err != nil || stood == nil {
			return fmt.Errorf("read %s: %v", issueKey, err)
		}
		return record.NewStore().PutStanding(ctx, tx, *stood, record.PhaseCopy{Phase: phase.Done})
	})
	if issue, refused := r.loadRefused(workflow.Event{}); refused != nil || issue.Phase != phase.Done || issue.Hold != nil {
		t.Fatalf("the load of the plan of an issue its record puts at done = %v, the issue %s (hold %+v), want it loaded at done", refused, issue.Phase, issue.Hold)
	}
}

func TestTheLoaderLoadsAPlanWhoseNeedsAreRecorded(t *testing.T) {
	t.Parallel()
	pair := []string{"implementer", "reviewer"}
	type standing struct {
		id    string
		state record.TaskState
	}
	for _, tc := range []struct {
		name  string
		tasks []contractTask
		stand []standing
	}{
		{name: "two tasks that no task needs, with the plan's needs recorded",
			tasks: []contractTask{{id: "a", needs: []string{"c"}, roles: pair}, {id: "b", roles: pair}, {id: "c", roles: pair}},
			stand: []standing{{"c", record.TaskDone}, {"a", record.TaskRunning}, {"b", record.TaskRunning}}},
		{name: "control: a plan of one task",
			tasks: []contractTask{{id: "a", roles: pair}},
			stand: []standing{{"a", record.TaskRunning}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, phase.Admitted, nil)
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				return putContractPlan(ctx, tx, false, tc.tasks...)
			})
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				tasks := make([]record.PlanTask, len(tc.stand))
				for i, task := range tc.stand {
					tasks[i] = record.PlanTask{Task: task.id, Place: contractStep(2), State: task.state}
				}
				return putContractTasks(ctx, tx, tasks...)
			})
			issue, refused := r.loadRefused(workflow.Event{})
			if refused != nil || issue.Hold != nil && issue.Hold.Reason == record.HoldPlanSinks {
				t.Fatalf("the load of %s = %v, the issue %s (hold %+v), want it loaded and not held", tc.name, refused, issue.Phase, issue.Hold)
			}
		})
	}
}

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
			if err := putContractTasks(ctx, tx,
				record.PlanTask{Task: "a", Place: contractStep(2), State: record.TaskDone, PassedHead: "head-a"},
				record.PlanTask{Task: "b", Place: contractStep(2), State: record.TaskRunning, PassedHead: "head-b"}); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `update plan_tasks set state = 'passed' where issue = $1 and generation = 7 and task = 'b'`, issueKey)
			return err
		}, planted: `state = 'passed' and running_kind = 'step' and position = 2`, want: "task b merges and is stored passed"},
		{name: "a task stored waiting for attestation at its merge", write: func(ctx context.Context, tx pgx.Tx) error {
			if err := putContractTasks(ctx, tx,
				record.PlanTask{Task: "a", Place: contractStep(2), State: record.TaskDone, PassedHead: "head-a"},
				record.PlanTask{Task: "b", Place: contractMerge, State: record.TaskRunning, PassedHead: "head-b"}); err != nil {
				return err
			}
			return waitForAttestation(ctx, tx, "b")
		}, planted: `state = 'running' and running_kind = 'merge' and step_wait = 'attestation'`,
			want: "task b is stored waiting for attestation at its merge"},
		{name: "a task stored waiting for a verifying at its merge", write: func(ctx context.Context, tx pgx.Tx) error {
			if err := putContractTasks(ctx, tx,
				record.PlanTask{Task: "a", Place: contractStep(2), State: record.TaskDone, PassedHead: "head-a"},
				record.PlanTask{Task: "b", Place: contractMerge, State: record.TaskRunning, PassedHead: "head-b"}); err != nil {
				return err
			}
			return waitForVerifying(ctx, tx, "b")
		}, planted: `state = 'running' and running_kind = 'merge' and step_wait = 'verifying'`,
			want: "task b is stored waiting for a verifying at its merge"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, phase.Admitted, nil)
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

func TestTheHoldOfAPlanOfTwoSinksLetsADeliveredOweThrough(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	owe := workflowEffects(r.apply(report.Key, workflow.NewReport(0, report)).Effects)[0]
	want := []workflow.Owed{{Effect: owe.ID, Claim: owe.Owe.Claim, Task: "default", Place: 2, Role: "implementer", Entry: 1}}
	if owed := r.load(workflow.Event{}).Owed; !reflect.DeepEqual(owed, want) || liveOf(r, workflow.ObligationStep) != 1 {
		t.Fatalf("before the hold the issue owes %+v with %d live step obligations, want %+v and one: the case's premise",
			owed, liveOf(r, workflow.ObligationStep), want)
	}
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into plan_tasks (issue, generation, task, plan_version, block_text, state)
			select issue, generation, 'z', plan_version, 'Do z.', 'waiting' from plan_tasks
			where issue = $1 and generation = 7 and task = 'default'`, issueKey); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into plan_steps (issue, generation, task, position, role, type)
			values ($1, 7, 'z', 1, 'implementer', 'implementation')`, issueKey)
		return err
	})
	issue, refused := r.loadRefused(workflow.NewReport(0, report))
	var held *corerun.HeldSubject
	if !errors.As(refused, &held) || issue.Phase != phase.Held || issue.Hold == nil || issue.Hold.Reason != record.HoldPlanSinks {
		t.Fatalf("the load of a report = %v, the issue %s (hold %+v), want it refused for the plan's tasks that no task needs",
			refused, issue.Phase, issue.Hold)
	}
	if result := r.apply(workflowcore.DeliveredKey(owe.ID), workflow.NewDelivered(0, owe.ID)); result.Held != "" {
		t.Fatalf("the delivered of the owe was refused %q, want it applied through the hold", result.Held)
	}
	if live, kept := liveOf(r, workflow.ObligationStep), r.keptIDs(); live != 0 || len(kept) != 0 {
		t.Fatalf("after the delivery %s has %d live step obligations and keeps %v, want none of either: the owe stays open and a later start of the implementer is lost",
			issueKey, live, kept)
	}
	if owed := r.load(workflow.NewDelivered(0, owe.ID)).Owed; owed != nil {
		t.Fatalf("after the delivery the issue owes %+v, want nothing", owed)
	}
}
