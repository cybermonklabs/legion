// The whole-daemon test of keyed agents that work across the tasks of one plan (check
// p9-agents-tasks, v-agents-tasks; plan row 5 of part P9), on the tasks rig (tasksRig,
// tasks_rig_test.go).
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// keyedAgentsPlan is the check's plan (Verification version 65): c has the steps implementer with
// the key cd and reviewer with the key r; d needs c and has the same two steps; a has the steps
// implementer and reviewer with no key; x and y need nothing and each has one step, implementer
// with the key k; and e needs a, d, x and y and has one step, reviewer with no key, so the plan has
// one last task. A step of the key owner other than acceptance is INFRA-4382's work, which this
// head does not carry, so the plan holds none (the check's words).
var keyedAgentsPlan = tasksPlan{order: []string{"c", "d", "a", "x", "y", "e"},
	needs: map[string][]string{"c": nil, "d": {"c"}, "a": nil, "x": nil, "y": nil, "e": {"a", "d", "x", "y"}},
	steps: map[string]string{"c": "implementer:cd reviewer:r", "d": "implementer:cd reviewer:r", "a": "implementer reviewer",
		"x": "implementer:k", "y": "implementer:k", "e": "reviewer"}}

// Check p9-agents-tasks (v-agents-tasks). The plan runs, the first review of a requesting changes,
// until every step of c, d, a, x and y has run. The implementer of d runs in the session that
// implemented c, and the reviewer of d in the session that reviewed c, each on the claim that did
// c's; those are two sessions. The task of each step names the working copy of its own task: its
// task's branch, as the store holds it, in the directory of that branch for the step's role
// (copyFor). Each step of a runs in a session of its own, which no step of another task or of
// a's other role runs in. After the failed review of a, its implementer's step runs again in the
// same session. The step of y starts only after the step of x ended, in the same session: while
// x's step runs, y's waits for its agent, and when y's starts x has passed its own step. x stands
// passed until e, which reads it, attests it, or done after that, and either says x's step ended.
//
// Then the same plan runs again, on an issue of its own, and the session file of cd is deleted
// before d starts: once c's implementer ended its step, its file leaves the pod's disk and its
// pane ends (loseSession). A fresh agent does the first step of d: the claim of cd, in a session
// that is not the lost one, after the pod refused the resume of the lost session's file. The
// owner gets one notice of the kind session-lost, which names the lost session. The task of that
// step says that the earlier session is gone (the abandoned session's sentence, which names it).
//
// Each walk is a subtest with a rig of its own, the second started once the first ended: a rig
// takes a NATS server of the package (workflowNATS), which testnats hands one test once, so the
// first walk's server is free when the second's rig takes one.
//
// Its control (the check's own): the same test with the key taken off the implementer of d, d's
// steps "implementer reviewer:r" in keyedAgentsPlan. The test then fails because that step gets a
// session of its own, not the session that implemented c.
func TestKeyedAgentsWorkAcrossTheTasksOfOnePlan(t *testing.T) {
	t.Parallel()
	t.Run("the plan runs with its keyed agents", func(t *testing.T) {
		r := newTasksRig(t, false)
		r.giveTasksPlan(keyedAgentsPlan)
		r.openGate(phase.Implementing)
		r.changesAsked["a"] = 1
		r.walkOn(func() bool {
			return r.took("a", phase.Reviewing) == 2 && r.took("c", phase.Reviewing) == 1 && r.took("d", phase.Reviewing) == 1 &&
				r.took("x", phase.Implementing) == 1 && r.took("y", phase.Implementing) == 1
		})

		cImplements, cReviews := r.stepOf("c", phase.Implementing, 1), r.stepOf("c", phase.Reviewing, 1)
		dImplements, dReviews := r.stepOf("d", phase.Implementing, 1), r.stepOf("d", phase.Reviewing, 1)
		if dImplements.session != cImplements.session || dImplements.token != cImplements.token {
			t.Fatalf("the implementer of d ran on %s in session %s, want the claim %s and the session %s that implemented c",
				dImplements.token, dImplements.session, cImplements.token, cImplements.session)
		}
		if dReviews.session != cReviews.session || dReviews.token != cReviews.token {
			t.Fatalf("the reviewer of d ran on %s in session %s, want the claim %s and the session %s that reviewed c",
				dReviews.token, dReviews.session, cReviews.token, cReviews.session)
		}
		if cImplements.session == cReviews.session {
			t.Fatalf("the implementer and the reviewer of c and d ran in one session %s, want two", cImplements.session)
		}

		branches := r.branchesOfTasks()
		for _, step := range r.walked {
			if want := r.copyFor(branches[step.task], claim.Role(step.role())); (toldCopy{branch: step.branch, dir: step.dir}) != want {
				t.Fatalf("the %s step %d of task %s was told the working copy %s in %s, want its own task's, %s in %s",
					step.phase, step.place, step.task, step.branch, step.dir, want.branch, want.dir)
			}
		}

		aImplements, aReviews := r.stepOf("a", phase.Implementing, 1), r.stepOf("a", phase.Reviewing, 1)
		if again := r.stepOf("a", phase.Implementing, 2); again.session != aImplements.session || again.token != aImplements.token {
			t.Fatalf("after the failed review of a, its implementer's step ran again on %s in session %s, want the claim %s and the session %s it ran in first",
				again.token, again.session, aImplements.token, aImplements.session)
		}
		if got, want := r.fileAt(r.lasts["a"], "a.txt"), "the work of task a\nrevision 1\n"; got != want {
			t.Fatalf("the implementer's work after the failed review of a is %q, want the requested revision %q", got, want)
		}
		for _, own := range []walkedStep{aImplements, aReviews} {
			for _, step := range r.walked {
				if step.session == own.session && (step.task != "a" || step.phase != own.phase) {
					t.Fatalf("the %s step of a ran in session %s, which the %s step of task %s ran in too: want each step of a in a session of its own",
						own.phase, own.session, step.phase, step.task)
				}
			}
		}

		x, y := r.stepOf("x", phase.Implementing, 1), r.stepOf("y", phase.Implementing, 1)
		if r.indexOf(x) > r.indexOf(y) {
			t.Fatalf("the step of y was taken before the step of x: want y's to start only after x's ended. The steps taken: %v", r.walkedLines())
		}
		if x.tasks["y"].wait != record.StepWaitAgent {
			t.Fatalf("while the step of x ran, y stood %+v: want its step waiting for its agent, k", x.tasks["y"])
		}
		if !y.tasks["x"].state.StepsPassed() {
			t.Fatalf("when the step of y started, x stood %+v: want x passed its own step or done, its step ended", y.tasks["x"])
		}
		if y.session != x.session || y.token != x.token {
			t.Fatalf("the step of y ran on %s in session %s, want the claim %s and the session %s of the step of x", y.token, y.session, x.token, x.session)
		}
	})

	t.Run("the same plan again, the session file of cd deleted before d starts", func(t *testing.T) {
		again := newTasksRig(t, false)
		again.giveTasksPlan(keyedAgentsPlan)
		again.openGate(phase.Implementing)
		var lost string
		var cd claim.Token
		again.afterStep = func(c *stepClaimant, step taskStep) {
			if step.task == "c" && step.phase == string(phase.Implementing) && lost == "" {
				lost, cd = c.session, c.token
				again.loseSession(c)
			}
		}
		var fresh *stepClaimant
		var first taskStep
		for fresh == nil {
			c, step := again.nextStep("the first step of d, after the session of cd was lost")
			if step.task == "d" && step.phase == string(phase.Implementing) {
				fresh, first = c, step
				continue
			}
			again.workStep(c, step)
		}
		if fresh.token != cd || fresh.session == lost {
			t.Fatalf("the first step of d went to %s in session %s, want cd's claim %s in a fresh session, not the lost %s", fresh.token, fresh.session, cd, lost)
		}
		again.pod.mu.Lock()
		refused := slices.Clone(again.pod.refusedResumes)
		again.pod.mu.Unlock()
		if want := string(cd) + " " + sessionFile(lost); !slices.Contains(refused, want) {
			t.Fatalf("the pod refused the Resumes %v, want the one of cd's lost session, %q", refused, want)
		}
		told := again.lostSessionNotices(lost)
		if len(told) != 1 {
			t.Fatalf("the owner of %s was told %d notices of the kind session-lost that name the lost session %s, want one: %+v", again.key, len(told), lost, told)
		}
		if quoted := strconv.Quote(lost); !strings.Contains(first.text, quoted) || !strings.Contains(first.text, "gone") {
			t.Fatalf("the task of the first step of d, which a fresh agent does, does not say that the earlier session %s is gone: %q", quoted, first.text)
		}
	})
}

// took is how many steps of task at phase the walk took (walked).
func (r *tasksRig) took(task string, at phase.Phase) int {
	count := 0
	for _, step := range r.walked {
		if step.task == task && step.phase == string(at) {
			count++
		}
	}
	return count
}

// stepOf is the nth step of task at phase the walk took, from 1; the test fails where it took fewer.
func (r *tasksRig) stepOf(task string, at phase.Phase, nth int) walkedStep {
	r.t.Helper()
	seen := 0
	for _, step := range r.walked {
		if step.task == task && step.phase == string(at) {
			if seen++; seen == nth {
				return step
			}
		}
	}
	r.t.Fatalf("the walk took %d steps of task %s in %s, want at least %d. The steps taken: %v", seen, task, at, nth, r.walkedLines())
	return walkedStep{}
}

// indexOf is the place of step among the steps the walk took, in the order taken.
func (r *tasksRig) indexOf(step walkedStep) int {
	return slices.IndexFunc(r.walked, func(taken walkedStep) bool {
		return taken.task == step.task && taken.phase == step.phase && taken.place == step.place && taken.token == step.token
	})
}

// walkedLines is each step the walk took, one line each, in the order taken.
func (r *tasksRig) walkedLines() []string {
	lines := make([]string, len(r.walked))
	for i, step := range r.walked {
		lines[i] = fmt.Sprintf("task %s %s step %d by %s in %s", step.task, step.phase, step.place, step.token, step.session)
	}
	return lines
}

// branchesOfTasks is the branch each task of the issue's plan works on, as the store holds it now
// (record.PlanTask.BranchOf: legion/<KEY> for a row that holds none).
func (r *tasksRig) branchesOfTasks() map[string]string {
	r.t.Helper()
	rows, err := r.st.Pool().Query(context.Background(), `select task, branch from plan_tasks where issue = $1
		and generation = (select max(generation) from plan_tasks where issue = $1)`, r.key)
	if err != nil {
		r.t.Fatalf("read the branches of the tasks of %s: %v", r.key, err)
	}
	defer rows.Close()
	branches := map[string]string{}
	for rows.Next() {
		var task, branch string
		if err := rows.Scan(&task, &branch); err != nil {
			r.t.Fatal(err)
		}
		branches[task] = record.PlanTask{Task: task, Branch: branch}.BranchOf(r.key)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	return branches
}

// loseSession is the loss of c's session where no store holds it any more: its file leaves the
// pod's disk, so the pod refuses its Resume (tasksPod.Resume), and its pane ends, its process
// gone at the next probe (fake.Runtime.ScriptProbeOf), so the daemon launches its claim again,
// whose pane the walk meets as a new one (ended, attach).
func (r *tasksRig) loseSession(c *stepClaimant) {
	r.t.Helper()
	if err := os.Remove(r.local(c.issue, sessionFile(c.session))); err != nil {
		r.t.Fatalf("delete the session file of %s: %v", c.token, err)
	}
	r.ended[c.token] = true
	r.rt.ScriptProbeOf(c.token, fake.ProbeResult{Kind: runtime.Gone})
	c.closeConn()
}

// lostSessionNotices is each notice of the kind session-lost the daemon published to the issue's
// owner, its architect, that names session, once at least one has come within stepRecordsWait.
func (r *tasksRig) lostSessionNotices(session string) []record.Notice {
	r.t.Helper()
	topic := notify.RoleTopicPrefix + string(r.token(claim.RoleArchitect))
	var told []record.Notice
	read := func() []record.Notice {
		var notices []record.Notice
		for _, published := range r.notices.acceptedOn(topic) {
			var notice record.Notice
			if err := json.Unmarshal([]byte(published.Payload), &notice); err != nil {
				r.t.Fatalf("decode the notice payload %q: %v", published.Payload, err)
			}
			if notice.Kind == "session-lost" && strings.Contains(notice.Reason, session) {
				notices = append(notices, notice)
			}
		}
		return notices
	}
	if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool {
		told = read()
		return len(told) > 0
	}) {
		r.t.Fatalf("within %s the owner of %s was told no notice of the kind session-lost that names %s; its topic %s holds %+v",
			stepRecordsWait, r.key, session, topic, r.notices.acceptedOn(topic))
	}
	return told
}
