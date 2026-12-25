package daemon

import (
	"context"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func independentReaderPlan() tasksPlan {
	return tasksPlan{
		order: []string{"a", "c", "m"},
		needs: map[string][]string{"c": {"a"}, "m": {"c"}},
		steps: map[string]string{"a": "implementer", "c": "input-check", "m": "implementer tester"},
		text:  map[string]string{"c": "Check a's committed work and report pass or fail."},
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
