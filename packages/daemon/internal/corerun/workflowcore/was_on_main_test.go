package workflowcore_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// A step that keeps that a task's work was on main (workflow.Task.WasOnMain: the core sets it where
// it drops the fact that showed it) has Save mark the task's row (record.Store.MarkWasOnMain), and
// the next Load reads it back. A later step whose state no longer holds it writes nothing over it:
// no write clears it. The control is the load before that step, which reads the task as never on
// main.
//
// The fault it catches is a Save or a Load that leaves the field out, so the task reads as never on
// main at the next event and its work can be returned.
func TestAWasOnMainRiseIsKeptOnTheTaskRow(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Reviewing, nil)
	if task := r.load(workflow.Event{}).Tasks[0]; task.WasOnMain {
		t.Fatal("premise: the task loads WasOnMain before any step set it")
	}
	r.carry("fact-falls", func(s *workflow.State) { s.Tasks[0].WasOnMain = true })
	marked := `select count(*) from plan_tasks where issue = $1 and task = 'default' and was_on_main`
	if n := r.count(marked, issueKey); n != 1 {
		t.Fatalf("plan_tasks rows of the task marked was_on_main after the step = %d, want 1", n)
	}
	if task := r.load(workflow.Event{}).Tasks[0]; !task.WasOnMain {
		t.Fatal("the task reloads WasOnMain false after the step that set it, want true")
	}
	r.carry("dropped", func(s *workflow.State) { s.Tasks[0].WasOnMain = false })
	if task := r.load(workflow.Event{}).Tasks[0]; !task.WasOnMain || r.count(marked, issueKey) != 1 {
		t.Error("a step whose state dropped WasOnMain cleared the task's mark, want it kept")
	}
}
