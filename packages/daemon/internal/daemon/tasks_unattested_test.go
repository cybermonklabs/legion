package daemon

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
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
	r := newTasksRig(t, false)
	p := independentReaderPlan()
	artifact := r.document("plan.md", inputCheckRole+r.planText(p))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register_plan version 1 = %d %s, want 200", status, body)
	}
	r.openGate(phase.Implementing)
	start := r.takeStarts("a")["a"]
	p.order = []string{"a", "m"}
	p.needs = map[string][]string{"m": {"a"}}
	if replaced := r.upload("plan.md", inputCheckRole+r.planText(p), r.live(artifact).Token); replaced.id != artifact || replaced.version != 2 {
		t.Fatalf("the replacement of plan.md stored %+v, want version 2 of %s", replaced, artifact)
	}
	if status, body := r.registerPlan(artifact, 2); status != http.StatusOK {
		t.Fatalf("register_plan version 2 = %d %s, want 200", status, body)
	}
	if states := r.taskStates(); len(states) != 2 || states["a"] != record.TaskRunning || states["m"] != record.TaskWaiting {
		t.Fatalf("tasks after version 2 = %v, want a still running and m waiting for it", states)
	}
	step, _ := taskStepOf(start.prompt)
	r.workStep(start.agent, step)
}

func independentReaderPlan() tasksPlan {
	return tasksPlan{
		order: []string{"a", "c", "m"},
		needs: map[string][]string{"c": {"a"}, "m": {"c"}},
		steps: map[string]string{"a": "implementer", "c": "input-check", "m": "implementer tester"},
		text:  map[string]string{"c": "Check a's committed work and report pass or fail."},
	}
}

func TestAnImplementationTaskWaitsForItsIndependentAttester(t *testing.T) {
	t.Parallel()
	for _, reader := range []struct {
		name  string
		phase phase.Phase
	}{
		{"read_only_checker", phase.Step},
		{"externally_prepared_legacy_tester", phase.Testing},
	} {
		t.Run(reader.name, func(t *testing.T) {
			t.Parallel()
			r := newTasksRig(t, false)
			if reader.phase == phase.Testing {
				r.seedLegacyTasksPlan(tasksPlan{
					order: []string{"a", "c"},
					needs: map[string][]string{"c": {"a"}},
					steps: map[string]string{"a": "implementer", "c": "tester"},
				})
			} else {
				r.giveTasksPlanWithInputCheck(independentReaderPlan())
			}
			r.openGate(phase.Implementing)
			if !r.runAttests() {
				t.Fatalf("the run of %s has task attestations disabled", r.key)
			}
			start := r.takeStarts("a")["a"]
			step, _ := taskStepOf(start.prompt)
			r.workStep(start.agent, step)

			checker, check := r.stepWhere("c's attesting step", func(step taskStep) bool {
				return step.task == "c" && step.phase == string(reader.phase)
			})
			r.assertAWaitedForC(reader.phase)
			head := r.lasts["a"]
			if reader.phase == phase.Testing {
				r.prepareLegacyTask(checker, check, head)
				r.workStep(checker, check)
			} else {
				if checker.role != "input-check" || check.dir != r.issueDir() || check.branch != claim.IssueBranch(r.key) ||
					head == "" || !strings.Contains(check.text, "Input revisions: a at `"+head+"`.") {
					t.Fatalf("c got %+v as %s; want the input checker in the issue's working copy pinned to a at %s", check, checker.role, head)
				}
				r.inPod(check.dir, "fetch", "--no-tags", "--no-write-fetch-head", "--refmap=", "origin", head)
				if got := r.inPod(check.dir, "show", head+":a.txt"); got != strings.TrimSpace(r.workOf("a")["a.txt"]) {
					t.Fatalf("c read a.txt at %s as %q; want a's committed work", head, got)
				}
				req := api.HandoffCompleteRequest{Summary: "a's work passes", Verdict: "pass", Commit: head}
				if status, body := r.complete(checker, req); status != http.StatusOK {
					t.Fatalf("c's custom reader completion = %d %s, want 200", status, body)
				}
				checker.endTurn()
			}
			r.walkOn(nil)
			if reader.phase == phase.Step {
				branch := claim.TaskBranch(r.key, "c")
				if _, made := r.copyOf(branch); made || r.repo.Head(t, branch) != "" || r.openPullOf(branch) != 0 {
					t.Fatalf("the read-only checker acquired a branch, working copy, or pull request for %s", branch)
				}
			}
			if state, passes := r.taskStates()["a"], r.attestationsOf("a"); state != record.TaskDone || !slices.Equal(passes, []string{"c@1"}) {
				t.Errorf("task a ended %s with passing attestations %v, want done and attested by c's first step (c@1)", state, passes)
			}
		})
	}
}

func (r *tasksRig) runAttests() bool {
	r.t.Helper()
	var attests bool
	if err := r.st.Pool().QueryRow(context.Background(), `select task_attestations from run_retros
		where issue = $1 and generation = (select generation from issues where key = $1)`, r.key).Scan(&attests); err != nil {
		r.t.Fatalf("read the run of %s: %v", r.key, err)
	}
	return attests
}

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

func (r *tasksRig) assertAWaitedForC(at phase.Phase) {
	r.t.Helper()
	for _, step := range r.walked {
		if step.task == "c" && step.phase == string(at) {
			if got := step.tasks["a"].state; got != record.TaskPassed {
				r.t.Errorf("a stood %s when c's reader was taken, want passed: a waits for its attester", got)
			}
			return
		}
	}
	r.t.Errorf("the walk took no %s step of c", at)
}
