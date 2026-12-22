package daemon

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestPlanWithLoneImplementerRuns(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	artifact := r.document("plan.md", r.planText(tasksPlan{
		order: []string{"a"},
		steps: map[string]string{"a": "implementer"},
	}))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register_plan version 1 = %d %s, want 200", status, body)
	}
	r.openGate(phase.Implementing)
	start := r.takeStarts("a")["a"]
	step, _ := taskStepOf(start.prompt)
	if step.phase != string(phase.Implementing) {
		t.Fatalf("task a started in %s, want %s", step.phase, phase.Implementing)
	}
	r.workStep(start.agent, step)
}

func TestPlanVersionCanDeleteOnlyReader(t *testing.T) {
	t.Parallel()
	for _, listed := range []bool{false, true} {
		name := "need alone"
		if listed {
			name = "explicit attester"
		}
		t.Run(name, func(t *testing.T) {
			r := newTasksRig(t, false)
			p := tasksPlan{
				order: []string{"a", "c"},
				needs: map[string][]string{"c": {"a"}},
				steps: map[string]string{"a": "implementer", "c": "tester"},
			}
			if listed {
				p.attests = map[string][]string{"c": {"a"}}
			}
			artifact := r.document("plan.md", r.planText(p))
			if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
				t.Fatalf("register_plan version 1 = %d %s, want 200", status, body)
			}
			r.openGate(phase.Implementing)
			if !r.runAttests() {
				t.Fatalf("the run of %s has task attestations disabled", r.key)
			}
			start := r.takeStarts("a")["a"]
			r.editPlan(artifact, map[string]any{"op": "delete", "block": "c"}, 2)
			status, body := r.registerPlan(artifact, 2)
			states := r.taskStates()
			if listed {
				if status != http.StatusConflict || !strings.Contains(body, "task a is running, so a later version can change only its text.") {
					t.Fatalf("register_plan version 2 = %d %s, want 409 for changing a's attesters", status, body)
				}
				if len(states) != 2 || states["a"] != record.TaskRunning || states["c"] != record.TaskWaiting {
					t.Fatalf("tasks after refusal = %v, want a running and c waiting", states)
				}
			} else {
				if status != http.StatusOK {
					t.Fatalf("register_plan version 2 = %d %s, want 200", status, body)
				}
				if len(states) != 1 || states["a"] != record.TaskRunning {
					t.Fatalf("tasks after version 2 = %v, want only a, still running", states)
				}
			}
			step, _ := taskStepOf(start.prompt)
			r.workStep(start.agent, step)
		})
	}
}

func TestAnImplementationTaskWaitsForItsIndependentAttester(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	artifact := r.document("plan.md", r.planText(tasksPlan{
		order:   []string{"a", "c"},
		needs:   map[string][]string{"c": {"a"}},
		attests: map[string][]string{"c": {"a"}},
		steps:   map[string]string{"a": "implementer", "c": "tester"},
	}))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register_plan version 1 = %d %s, want 200", status, body)
	}
	r.openGate(phase.Implementing)
	if !r.runAttests() {
		t.Fatalf("the run of %s has task attestations disabled", r.key)
	}
	start := r.takeStarts("a")["a"]
	step, _ := taskStepOf(start.prompt)
	r.workStep(start.agent, step)
	r.walkOn(nil)
	r.assertAWaitedForC()
	if state, passes := r.taskStates()["a"], r.attestationsOf("a"); state != record.TaskDone || !slices.Equal(passes, []string{"c@1"}) {
		t.Errorf("task a ended %s with passing attestations %v, want done and attested by c's tester (c@1)", state, passes)
	}
}

// runAttests is the run's run_retros.task_attestations, which selects the attestation rules.
func (r *tasksRig) runAttests() bool {
	r.t.Helper()
	var attests bool
	if err := r.st.Pool().QueryRow(context.Background(), `select task_attestations from run_retros
		where issue = $1 and generation = (select generation from issues where key = $1)`, r.key).Scan(&attests); err != nil {
		r.t.Fatalf("read the run of %s: %v", r.key, err)
	}
	return attests
}

// attestationsOf is each passing attestation of task, `<attester>@<position>`.
func (r *tasksRig) attestationsOf(task string) []string {
	r.t.Helper()
	rows, err := r.st.Pool().Query(context.Background(), `select attester || '@' || position from task_attestations
		where issue = $1 and task = $2 and verdict = 'pass' order by attester, position`, r.key, task)
	if err != nil {
		r.t.Fatalf("read the attestations of task %s of %s: %v", task, r.key, err)
	}
	defer rows.Close()
	passes := []string{}
	for rows.Next() {
		var pass string
		if err := rows.Scan(&pass); err != nil {
			r.t.Fatal(err)
		}
		passes = append(passes, pass)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	return passes
}

// assertAWaitedForC fails the test unless a stood passed, not done, when c's tester was taken.
func (r *tasksRig) assertAWaitedForC() {
	r.t.Helper()
	for _, step := range r.walked {
		if step.task == "c" && step.phase == string(phase.Testing) {
			if got := step.tasks["a"].state; got != record.TaskPassed {
				r.t.Errorf("a stood %s when c's tester was taken, want passed: a waits for its attester", got)
			}
			return
		}
	}
	r.t.Error("the walk took no tester step of c")
}
