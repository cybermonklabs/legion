package workflowcore_test

import (
	"context"
	"fmt"
	"reflect"
	"slices"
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
	id, err := recordtest.TaskOf(ctx, tx, records, issueKey, 7, task)
	if err != nil {
		return err
	}
	return records.MoveTask(ctx, tx, id, place, state)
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

func TestTheLoaderLetsEachTaskTakeItsOwnMerge(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Admitted)
	records := record.NewStore()
	pair := []string{"implementer", "reviewer"}
	a := record.PullRequest{Issue: issueKey, Generation: 7, Repo: "sjawhar/legion", Task: "a", Number: 41,
		Base: "main", HeadSHA: "head-a", State: record.PullRequestMerged, MergeSHA: "merge-a", MergedAt: epoch, MergedAsOwn: true, Failing: []string{}}
	b := record.PullRequest{Issue: issueKey, Generation: 7, Repo: "sjawhar/legion", Task: "b", Number: 42,
		Base: "main", HeadSHA: "head-b", State: record.PullRequestOpen, Failing: []string{}}
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if err := putContractPlan(ctx, tx, false, contractTask{id: "a", roles: pair}, contractTask{id: "b", roles: pair}); err != nil {
			return err
		}
		issue, err := records.Issue(ctx, tx, issueKey)
		if err != nil {
			return err
		}
		issue.OwnState = ""
		if err := records.PutStanding(ctx, tx, *issue, record.PhaseCopy{Phase: phase.Merging}); err != nil {
			return err
		}
		for _, pr := range []*record.PullRequest{&a, &b} {
			id, err := recordtest.TaskOf(ctx, tx, records, issueKey, 7, pr.Task)
			if err != nil {
				return err
			}
			if pr.Branch, err = records.AssignTaskBranch(ctx, tx, id); err != nil {
				return err
			}
			if err := records.MoveTask(ctx, tx, id, contractMerge, record.TaskRunning); err != nil {
				return err
			}
			if err := records.PutPullRequest(ctx, tx, *pr); err != nil {
				return err
			}
		}
		return nil
	})
	settle := func(at time.Time, wantTask string, wantNumber int64, early bool) workflow.State {
		t.Helper()
		event := workflow.NewSettle(workflowcore.TimeOf(at))
		state := r.load(event)
		next, effects := workflow.Step(state, event)
		var tasks []string
		var pulls []workflow.PullRequestKey
		var flags []bool
		for _, effect := range effects {
			if effect.Kind == workflow.EffectTakeMerge {
				tasks = append(tasks, effect.Step.Task)
				pulls = append(pulls, effect.Merge)
				flags = append(flags, effect.MergeEarly)
			}
		}
		if !slices.Equal(tasks, []string{wantTask}) ||
			!slices.Equal(pulls, []workflow.PullRequestKey{{Repo: "sjawhar/legion", Number: wantNumber}}) ||
			!slices.Equal(flags, []bool{early}) {
			t.Fatalf("merge takes tasks/pulls/early = %v/%v/%v, want %s/#%d/%t; close held %t, issue state %q, task states/pulls %s/%s %s/%s",
				tasks, pulls, flags, wantTask, wantNumber, early, state.CloseHeld, state.OwnState,
				state.Tasks[0].State, state.Tasks[0].PullState, state.Tasks[1].State, state.Tasks[1].PullState)
		}
		if len(next.Tasks) != 2 || next.Tasks[0].ID != "a" || next.Tasks[1].ID != "b" {
			t.Fatalf("settled tasks = %+v, want a and b", next.Tasks)
		}
		return next
	}
	settleWithoutMerge := func(state workflow.State) {
		t.Helper()
		_, effects := workflow.Step(state, workflow.NewSettle(workflowcore.TimeOf(epoch)))
		for _, effect := range effects {
			if effect.Kind == workflow.EffectTakeMerge {
				t.Fatalf("settle took an unqualified or already applied merge: %+v", effect)
			}
		}
	}
	for _, unqualified := range []record.PullRequest{
		{Base: "release", MergeSHA: a.MergeSHA},
		{Base: a.Base},
	} {
		row := a
		row.Base, row.MergeSHA = unqualified.Base, unqualified.MergeSHA
		r.write(func(ctx context.Context, tx pgx.Tx) error {
			return records.PutPullRequest(ctx, tx, row)
		})
		settleWithoutMerge(r.load(workflow.NewSettle(workflowcore.TimeOf(epoch))))
	}
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPullRequest(ctx, tx, a)
	})
	first := settle(epoch, "a", 41, true)
	if first.Tasks[0].State != workflow.TaskDone || first.Tasks[1].State != workflow.TaskRunning {
		t.Fatalf("after a's merge, a = %s and b = %s; want done and running", first.Tasks[0].State, first.Tasks[1].State)
	}
	settleWithoutMerge(first)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if err := standTask(ctx, tx, "a", contractMerge, record.TaskDone); err != nil {
			return err
		}
		b.State, b.MergeSHA, b.MergedAt, b.MergedAsOwn = record.PullRequestMerged, "merge-b", epoch.Add(time.Minute), true
		return records.PutPullRequest(ctx, tx, b)
	})
	last := settle(epoch.Add(time.Minute), "b", 42, false)
	if last.Tasks[0].State != workflow.TaskDone || last.Tasks[1].State != workflow.TaskVerifying {
		t.Fatalf("after b's merge, a = %s and b = %s; want done and verifying", last.Tasks[0].State, last.Tasks[1].State)
	}
}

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
