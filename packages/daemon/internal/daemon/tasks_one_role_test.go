// The whole-daemon test of three tasks of one role that run at one time (check p9-three-of-one-role,
// v-three-of-one-role; plan row 4 of part P9), on the tasks rig (tasksRig, tasks_rig_test.go).
package daemon

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const inputCheckRole = ":::plan_role{#input-check type=\"testing\"}\nCheck the input revisions and report pass or fail.\n:::\n\n"

func (r *tasksRig) giveTasksPlanWithInputCheck(p tasksPlan) {
	r.t.Helper()
	r.registeredRunning(r.document("plan.md", inputCheckRole+r.planText(p)), 1)
}

// threeOfOneRole starts a, b and c with independent implementers. Each has its own reviewer and
// d needs all three. The implementer of d joins those inputs for the final custom check.
var threeOfOneRole = tasksPlan{order: []string{"a", "b", "c", "d"},
	needs: map[string][]string{"a": nil, "b": nil, "c": nil, "d": {"a", "b", "c"}},
	steps: map[string]string{"a": "implementer reviewer", "b": "implementer reviewer", "c": "implementer reviewer", "d": "implementer input-check"},
	text:  map[string]string{"d": prepareTaskText}}

// Check p9-three-of-one-role (v-three-of-one-role). Once Legion takes the plan, the three steps run
// at one time: the first step of each of a, b and c is given before any of them is done, and the
// store holds the three tasks running together. They are three agents, implementer, implementer-2
// and implementer-3, with three claims, which the daemon holds working at once, and three
// sessions, each the session its claim's agent registered. They work in three working copies that
// are three directories, each a working copy of its own task's branch: the issue's own on
// legion/<KEY>, and the copy of each other task's branch beside it, which that task's agent makes
// in its own turn with the `legion working-copy` its task offers (tasksRig.startChange); no send
// changes a copy, so no task waits for another's. Each agent starts in the one pod of the issue,
// and Legion asks for no other pod (inOnePod).
//
// Its control (the check's own): the same test where the three steps name one key k, the plan's
// steps of a, b and c each "implementer:k reviewer". One first step then runs and the other two wait for k, and
// the test fails at noStepWaitsForItsAgent, naming both tasks whose first steps wait for the agent.
func TestThreeTasksOfOneRoleRunAtOneTime(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	r.giveTasksPlanWithInputCheck(threeOfOneRole)
	r.openGate(phase.Implementing)
	r.noStepWaitsForItsAgent("a", "b", "c")
	starts := r.takeStarts("a", "b", "c")

	for _, task := range []string{"a", "b", "c"} {
		if r.together[task] != record.TaskRunning {
			t.Fatalf("once the first steps of a, b and c were all taken, the tasks stood %v: want the three running at one time", r.together)
		}
	}
	var names []claim.Agent
	sessions := map[string]string{}
	dirs := map[string]string{}
	for _, task := range []string{"a", "b", "c"} {
		c := starts[task].agent
		_, name, _ := c.token.Cut()
		names = append(names, name)
		held := r.d.claim(c.token)
		if held.Role != claim.RoleImplementer || held.State != string(supervise.StateWorking) || held.Session != c.session {
			t.Fatalf("the claim %s that took task %s's first step is held as %s, %s, in session %q: want an implementer's claim working in the session its agent registered, %q",
				c.token, task, held.Role, held.State, held.Session, c.session)
		}
		if other, taken := sessions[c.session]; taken {
			t.Fatalf("tasks %s and %s run in one session %s: want a session of its own for each", other, task, c.session)
		}
		sessions[c.session] = task
		told := r.told[task]
		if other, taken := dirs[told.dir]; taken || told.dir == "" {
			t.Fatalf("task %s was told the working copy %+v, which task %q was told too: want three directories, one for each task", task, told, other)
		}
		dirs[told.dir] = task
		if on := r.inPod(told.dir, "rev-parse", "--abbrev-ref", "HEAD"); on != told.branch {
			t.Fatalf("the directory %s task %s was told holds a working copy on %s, want its branch %s", told.dir, task, on, told.branch)
		}
		want := r.taskDir(told.branch)
		if told.dir != want {
			t.Fatalf("task %s was told the directory %s for %s, want that branch's working copy %s", task, told.dir, told.branch, want)
		}
	}
	slices.Sort(names)
	if want := []claim.Agent{"implementer", "implementer-2", "implementer-3"}; !slices.Equal(names, want) {
		t.Fatalf("the first steps of a, b and c went to the agents %v, want three agents %v", names, want)
	}
	var claims int
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from claims where issue = $1 and role = 'implementer'`, r.key).Scan(&claims); err != nil {
		t.Fatal(err)
	}
	if claims != 3 {
		t.Fatalf("the store holds %d claims of the implementer on %s, want 3", claims, r.key)
	}
	r.inOnePod()
}

func TestAPreparedCustomCheckJoinsAndMergesItsInputs(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	r.giveTasksPlanWithInputCheck(threeOfOneRole)
	r.openGate(phase.Implementing)
	r.walkOn(func() bool { return r.took("d", phase.Implementing) == 1 })
	checker, step := r.nextStep("the final custom check")
	if step.task != "d" || step.phase != string(phase.Step) || checker.role != "input-check" {
		t.Fatalf("the final step = %+v from %s, want d's input-check", step, checker.role)
	}
	head := r.inPod(step.dir, "rev-parse", "HEAD")
	for _, task := range []string{"a", "b", "c"} {
		if input := r.lasts[task]; input == "" || !r.ancestor(input, head) {
			t.Errorf("%s at %s is not in the custom check's head %s", task, input, head)
		}
	}
	if status, body := r.complete(checker, api.HandoffCompleteRequest{Summary: "Checked the three inputs.", Commit: head, Verdict: "pass"}); status != 200 {
		t.Fatalf("complete the custom check on the prepared head: %d %s", status, body)
	}
	checker.endTurn()
	r.walkOn(nil)
	if !r.ancestor(head, r.repo.Head(t, "main")) {
		t.Fatalf("main does not contain the checked head %s", head)
	}
}

func TestACustomCheckWithoutAnImplementerReadsTheInputWithoutCreatingItsBranch(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	r.giveTasksPlanWithInputCheck(tasksPlan{
		order: []string{"a", "b", "c"},
		needs: map[string][]string{"b": {"a"}, "c": {"b"}},
		steps: map[string]string{"a": "implementer reviewer", "b": "input-check", "c": "implementer reviewer"},
		text:  map[string]string{"b": "Inspect the input commit and report pass or fail."},
	})
	r.openGate(phase.Implementing)
	r.walkOn(func() bool { return r.took("a", phase.Reviewing) == 1 })
	checker, step := r.nextStep("b's custom check")
	if step.task != "b" || step.phase != string(phase.Step) || checker.role != "input-check" {
		t.Fatalf("the next step = %+v from %s, want b's input-check", step, checker.role)
	}
	head := r.lasts["a"]
	if head == "" || step.dir != r.issueDir() ||
		!strings.Contains(step.text, "Input revisions: a at `"+head+"`.") ||
		!strings.Contains(step.text, "Use the issue's working copy for read-only inspection.") ||
		!strings.Contains(step.text, "Call `handoff_complete` with `report` set to a JSON object whose `head` is the commit you checked.") {
		t.Fatalf("b received directory %q and brief %q; want issue copy %q with read-only input %q", step.dir, step.text, r.issueDir(), head)
	}
	r.inPod(step.dir, "fetch", "--no-tags", "--no-write-fetch-head", "--refmap=", "origin", head)
	if got := r.inPod(step.dir, "show", head+":a.txt"); got != strings.TrimSpace(r.workOf("a")["a.txt"]) {
		t.Fatalf("b reads %q at %s; want a's work", got, head)
	}
	if status, body := r.complete(checker, api.HandoffCompleteRequest{Summary: "Checked the input.", Commit: head, Verdict: "pass"}); status != 200 {
		t.Fatalf("complete the read-only custom check: %d %s", status, body)
	}
	checker.endTurn()
	r.walkOn(nil)
	branch := claim.TaskBranch(r.key, "b")
	if _, made := r.copyOf(branch); made || r.repo.Head(t, branch) != "" {
		t.Fatalf("the read-only check created a branch or working copy for %s", branch)
	}
	if !r.ancestor(head, r.repo.Head(t, "main")) {
		t.Fatalf("main does not contain the checked head %s", head)
	}
}

// noStepWaitsForItsAgent waits for each task's open step, or for one open step and all the other
// steps waiting for its agent. It reports every waiter together so the first waiter does not hide
// a second task's wait for the same key.
func (r *tasksRig) noStepWaitsForItsAgent(tasks ...string) {
	r.t.Helper()
	var rows map[string]taskRow
	var waiting []string
	if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool {
		rows = r.taskRows()
		waiting = waiting[:0]
		open := 0
		for _, task := range tasks {
			row := rows[task]
			if row.state != record.TaskRunning {
				return false
			}
			if row.wait == record.StepWaitAgent {
				waiting = append(waiting, task)
			} else if row.wait == record.StepWaitNone && row.open {
				open++
			}
		}
		return open == len(tasks) || open == 1 && len(waiting) == len(tasks)-1
	}) {
		r.t.Fatalf("within %s the tasks of %s stood %v: want %v running", stepRecordsWait, r.key, rows, tasks)
	}
	if len(waiting) != 0 {
		r.t.Fatalf("the first steps of tasks %v wait for their agent while another task's step holds it: want each of %v its own agent at one time. The steps: %v. The tasks: %v",
			waiting, tasks, threeOfOneRole.steps, rows)
	}
}
