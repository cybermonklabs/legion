// The whole-daemon test of a plan of two tasks of the top level that do not need each other (the
// spec's check v-merge, its second run), on the tasks rig (tasksRig, tasks_rig_test.go).
package daemon

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// twoApart is the plan of the check: a and b each run `implementer tester` and need nothing, so
// each merges by itself; the tester attests its own task's work, which its merge waits for.
var twoApart = tasksPlan{order: []string{"a", "b"}, needs: map[string][]string{"a": nil, "b": nil},
	steps: map[string]string{"a": "implementer tester", "b": "implementer tester"}}

// register_plan takes the plan, a and b run at one time, and each walks to its own merge: both
// pull requests merge into main, one at a time on the issue's one merger. The first merge makes
// its task done and leaves the issue in the workflow, neither done nor in verifying; the run's
// retro opened beside the merge of that first task, given to its own implementer (run_retros); the
// second merge is the issue's last, and the issue is done after it. The second task's retro is not
// asserted: a run has one retro (record.RunRetro), and one retro of each task is plan row
// p-attest's.
//
// Its control: the release before, whose register_plan refuses the plan as two tasks that no task
// needs, so the rig fails at giveTasksPlan.
func TestTwoTopLevelTasksEachMergeAndTheIssueIsDoneAfterBoth(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	r.giveTasksPlan(twoApart)
	r.openGate(phase.Implementing)
	starts := r.takeStarts("a", "b")
	for _, task := range []string{"a", "b"} {
		step, _ := taskStepOf(starts[task].prompt)
		r.workStep(starts[task].agent, step)
	}
	var merged []string
	first := ""
	for len(merged) < 2 {
		c, step := r.nextStep("the next step of " + r.key)
		if phase.Phase(step.phase) != phase.Merging {
			r.workStep(c, step)
			continue
		}
		r.mergePull(step)
		// The merger's turn ends with its merge, so the daemon can hand it the other task's merge.
		c.endTurn()
		merged = append(merged, step.task)
		if len(merged) == 1 {
			first = step.task
			if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool { return r.taskStates()[first] == record.TaskDone }) {
				t.Fatalf("within %s of its merge task %s stands %v, want done", stepRecordsWait, first, r.taskStates())
			}
			if at := r.issuePhase(); at == phase.Done || at == phase.Verifying {
				t.Fatalf("after the merge of task %s alone %s stands in %s, want it in the workflow: the other task's merge is still to come", first, r.key, at)
			}
		}
	}
	r.waitPhase(phase.Done)
	if slices.Sort(merged); !slices.Equal(merged, []string{"a", "b"}) {
		t.Fatalf("the merges taken were of tasks %v, want one of a and one of b", merged)
	}
	var beside, opened bool
	var agent string
	if err := r.st.Pool().QueryRow(context.Background(), `select retro_beside_merge, opened_at is not null, agent from run_retros
		where issue = $1 order by generation desc limit 1`, r.key).Scan(&beside, &opened, &agent); err != nil {
		t.Fatalf("read the retro of %s's run: %v", r.key, err)
	}
	if want := starts[first].agent.token; !beside || !opened || claim.Token(agent) != want {
		t.Fatalf("the retro of %s's run is beside the merge %t, opened %t, by %q; want it opened beside the merge of task %s, the first to merge, by its implementer %s",
			r.key, beside, opened, agent, first, want)
	}
	for _, task := range []string{"a", "b"} {
		if work := r.fileAt("main", task+".txt"); work != "the work of task "+task+"\n" {
			t.Fatalf("main holds %q as %s.txt after both merges, want the work of task %s", work, task, task)
		}
	}
}

// issuePhase is the phase of the rig's issue as the store holds it now.
func (r *tasksRig) issuePhase() phase.Phase {
	r.t.Helper()
	var at string
	if err := r.st.Pool().QueryRow(context.Background(), `select phase from issues where key = $1`, r.key).Scan(&at); err != nil {
		r.t.Fatalf("read the phase of %s: %v", r.key, err)
	}
	return phase.Phase(at)
}
