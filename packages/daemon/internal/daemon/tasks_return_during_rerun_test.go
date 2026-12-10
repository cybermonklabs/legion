// The whole-daemon tests of a return that lands on a task while a step of it runs again for a
// stale pass (dispatch://INFRA-3570/spec R24), the cases of the check c-returns-together
// (dispatch://INFRA-6539/artifact/verification-md#b-c-returns-together) that this release
// reaches, on the tasks rig (tasksRig, tasks_rig_test.go): every report goes through the
// completion route, and every commit is pushed to the repository behind the rig's GitHub.
//
// Both walk one plan (rerunReturnPlan): a runs `implementer tester reviewer` and z, `tester`,
// needs a, so z's tester attests a, and z merges. a's implementer pushes H1, a's tester passes
// H1, and a's reviewer pushes a note of wording (H2) and a person approves H2, which passes a's
// last step with its tester's pass stale. The check's own plan, whose task 1 has a tester between
// two implementation steps, and its case of two failures at one head, need rules this release does
// not hold yet; these cases are the ones whose rules it holds.
package daemon

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A task that needs an implementation task starts once that task passed its own steps, while a
// step of it runs again for a stale pass, and a return of the task by the dependent's failure ends
// that run as a stop ends a step (root R24). a's last step passes at H2 with its tester's pass of
// H1 stale: z starts at once, beside a's tester's run again, which a's tester begins in its own
// session. z's tester fails a at the head it read, which holds H2, while that run is at work. a
// returns once, to its implementer, step 1, with z's report, and z waits at its gate. The run again
// ends stopped, returning nowhere, under the tester's claim and session; the tester is told on its
// role topic that the run ended and why; its pass still reads H1. Its report of that run, a pass at
// H2 made after the return, is refused 409 RERUN_ENDED and records nothing. The tester's claim
// keeps its session and is not launched again. a's implementer pushes its rework (H3) in its own
// session, a's tester runs at step 2 on H3 in its own session, not told that it runs again, and
// passes there, z's tester reads a again, and the issue closes, z's merge holding H3.
//
// The faults it catches, each with its one-site control and the line the test fails at:
//   - z waiting for a's rerun (workflow's needsDone reading `row.State == record.TaskPassed` in
//     place of `stored.PassedOwnSteps(row)`): "when a's tester ran again for its pass that <H2>
//     made stale, z stood ...: want it started beside that run";
//   - no return of a task that reruns (returnAttested's skip reading `input.State !=
//     record.TaskPassed`): "after z's tester failed a at <head>, a stands ...: want it running at its
//     implementer's step 1 with one return";
//   - the run again ended as the return's move names it (endStaleRerun without its nameEnd): "the
//     end of a's tester's run again at a's return never reached Dispatch: a's tester's run again
//     reads ... failed ...: want it ended stopped, returning nowhere";
//   - the agent not told (endStaleRerun returning nil in place of its enqueue of the message): the
//     wait "a's tester told that the return ended its run again" gives up;
//   - the check's third mutation, the late report of the ended run taken (rerunEndedRefusal
//     answering nil): "the tester's report of its run again at <H2>, which a's return ended, = 200
//     ...: want 409 RERUN_ENDED", the report then recorded on the tester's row as a report of a
//     phase its task left (leftItsPhase), moving nothing.
func TestAReturnEndsTheRunAgainOfAStaleStepAtWorkAndTheTasksThatNeedItStartBesideIt(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	w := r.walkToRerunBesideZ(false)
	joined := r.failAByZ(w)
	r.assertRerunEndedAtReturn(w, joined)

	late := api.HandoffCompleteRequest{Summary: "every criterion holds at the head the task named", Verdict: "pass", Commit: w.h2}
	late.HandoffID, late.HandoffVersion = r.writeHandoff(w.tester.session, "test")
	if status, body := r.complete(w.retester, late); status != http.StatusConflict || !strings.Contains(body, "RERUN_ENDED") {
		t.Fatalf("the tester's report of its run again at %s, which a's return ended, = %d %s: want 409 RERUN_ENDED", w.h2, status, body)
	}
	if read := r.passRead("a", 2); read != w.h1 {
		t.Fatalf("after the refused report, a's tester's pass reads %q, want %s: the refusal records nothing", read, w.h1)
	}
	w.retester.endTurn()
	if session := r.d.claim(w.tester.token).Session; session != w.tester.session {
		t.Fatalf("after a's return ended its run again, the tester's claim records session %q, want %s", session, w.tester.session)
	}
	r.reworkAfterRerunEnded(w, 3)
}

// A return ends the run again of a stale step whose start still waits at its agent's claim before
// that start reaches the agent (root R24). a's tester, idle, begins a turn of its own before the
// person approves H2, so the start of its run again, which the approval makes, waits at its claim
// (the supervisor queues a task for a claim in a turn until the claim is idle), while z starts and
// its tester takes its step. z's tester fails a while that start waits and the tester's pane holds
// no prompt of it. a returns once, to its implementer, with z's report. The run again ends stopped,
// returning nowhere; the tester is told why; its pass still reads H1. When the tester's own turn
// ends, the start that waited is dropped unsent: a's next steps are its implementer at step 1 and
// then its tester at step 2 on the rework, in the tester's own session, not told that it runs
// again. z's tester reads a again, and the issue closes, z's merge holding the rework.
//
// The faults it catches, each with its one-site control and the line the test fails at:
//   - the check's second mutation, the queued run left open at the return, so a's tester stays
//     ready (the daemon's stepStandsIn answering true, so a start queued at a claim goes to the
//     agent whatever run stands): the tester's dropped start reaches its pane once its turn ends,
//     and the test fails at "after z's tester failed a, the daemon gave task a's testing step 2
//     ...: want a's implementer at step 1 ..." or, where the implementer's prompt is taken first,
//     at "after a's implementer pushed its rework <H3>, the daemon gave task a's testing step 2 ...
//     told 'Step 2 of task a runs again ...': want a's tester at step 2 ... on the rework and not
//     on the run the return ended";
//   - a start that does not wait at a claim in a turn (a rig that cannot hold it queued): "after
//     the approval, the daemon gave task a's testing step 2 ... while a's tester was in a turn of
//     its own: want z's tester, a's run again queued at the tester's claim".
func TestAReturnEndsTheQueuedRunAgainOfAStaleStepBeforeItStarts(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	w := r.walkToRerunBesideZ(true)
	if held := len(w.tester.prompts); held != 0 || !r.taskRows()["a"].open || !r.rerunsStale("a") {
		t.Fatalf("before z's failure, a's tester's pane holds %d prompts, a's run open: %t, a marked as running a step again: %t; want a's run again open and marked, its start queued at the tester's claim and not sent",
			held, r.taskRows()["a"].open, r.rerunsStale("a"))
	}
	joined := r.failAByZ(w)
	r.assertRerunEndedAtReturn(w, joined)
	w.tester.endOwnTurn()
	if session := r.d.claim(w.tester.token).Session; session != w.tester.session {
		t.Fatalf("after a's return ended its queued run again, the tester's claim records session %q, want %s", session, w.tester.session)
	}
	r.reworkAfterRerunEnded(w, 2)
}

// rerunReturnPlan is the plan of both cases: a, `implementer tester reviewer`, which z needs, and
// z, `tester`, which attests a and merges.
var rerunReturnPlan = tasksPlan{order: []string{"a", "z"}, needs: map[string][]string{"z": {"a"}},
	steps: map[string]string{"a": "implementer tester reviewer", "z": "tester"}}

// zFailure is the summary of z's tester's failure of a, which a's return carries to a's implementer.
const zFailure = "z's tester finds that a.txt does not hold what z reads: a fails"

// rerunBesideZ is what walkToRerunBesideZ leaves: a's implementer and tester, the heads a's
// implementer (h1) and reviewer (h2) pushed, the tester's agent as it took its run again (retester,
// nil where that run's start waits at its claim), and z's tester with the step it took.
type rerunBesideZ struct {
	implementer, tester, retester *stepClaimant
	h1, h2                        string
	zTester                       *stepClaimant
	zStep                         taskStep
}

// walkToRerunBesideZ gives rerunReturnPlan and walks a until its last step passed with its
// tester's pass stale, and z's tester took its step beside a's tester's run again. a's implementer
// pushes H1, its tester passes H1, its reviewer pushes H2 (pushWording) and completes at H2, and a
// person approves H2 once the daemon's read of a's pull request holds it there. Where queued, a's
// tester begins a turn of its own before the approval, so the start of its run again waits at its
// claim; otherwise it takes that run, in its own claim and session, told that its step runs again
// from H1 to H2, and z has started by then. In both, z's first step, its tester, is taken next, and
// a then stands running, its run again open and marked (plan_tasks.reruns_stale).
func (r *tasksRig) walkToRerunBesideZ(queued bool) rerunBesideZ {
	t := r.t
	t.Helper()
	r.giveTasksPlan(rerunReturnPlan)
	r.openGate(phase.Implementing)
	starts := r.takeStarts("a")
	implemented, _ := taskStepOf(starts["a"].prompt)
	w := rerunBesideZ{implementer: starts["a"].agent}
	r.workStep(w.implementer, implemented)
	w.h1 = r.lasts["a"]

	var tested taskStep
	w.tester, tested = r.nextStep("a's tester")
	if tested.task != "a" || tested.phase != string(phase.Testing) || tested.place != 2 {
		t.Fatalf("after a's implementer pushed %s, the daemon gave task %s's %s step %d: want a's tester at step 2", w.h1, tested.task, tested.phase, tested.place)
	}
	r.workStep(w.tester, tested)
	reviewer, reviewed := r.nextStep("a's reviewer")
	if reviewed.task != "a" || reviewed.phase != string(phase.Reviewing) || reviewed.place != 3 {
		t.Fatalf("after a's tester passed %s, the daemon gave task %s's %s step %d: want a's reviewer at step 3", w.h1, reviewed.task, reviewed.phase, reviewed.place)
	}
	w.h2 = r.pushWording(reviewed)
	completed := api.HandoffCompleteRequest{Summary: "approved task a once its wording was fixed", Commit: w.h2}
	completed.HandoffID, completed.HandoffVersion = r.writeHandoff(reviewer.session, "review")
	if status, body := r.complete(reviewer, completed); status != http.StatusOK {
		t.Fatalf("the completion of a's reviewer at %s, the commit it pushed, = %d %s, want 200", w.h2, status, body)
	}
	reviewer.endTurn()
	number := r.openPullOf(reviewed.branch)
	testwait.Eventually(t, "the daemon's record of a's pull request at "+w.h2, func() bool {
		var head string
		if err := r.st.Pool().QueryRow(context.Background(), `select head_sha from pull_requests where issue = $1 and number = $2`, r.key, number).Scan(&head); err != nil {
			t.Fatalf("read the head of a's pull request #%d: %v", number, err)
		}
		return head == w.h2
	})
	if queued {
		w.tester.beginOwnTurn()
	}
	r.waitProcessed(r.personReviews(number, "APPROVED", w.h2))

	if !queued {
		var retest taskStep
		w.retester, retest = r.nextStep("a's tester again")
		if retest.task != "a" || retest.phase != string(phase.Testing) || retest.place != 2 || w.retester.token != w.tester.token || w.retester.session != w.tester.session ||
			!strings.Contains(retest.text, "Step 2 of task a runs again") || !strings.Contains(retest.text, "read what changed from "+w.h1+" to "+w.h2) {
			t.Fatalf("after a's reviewer pushed %s and a person approved it, the daemon gave task %s's %s step %d by %s in session %s, told %q: want a's tester again at step 2, in its claim %s and session %s, told to read what changed from %s to %s",
				w.h2, retest.task, retest.phase, retest.place, w.retester.token, w.retester.session, retest.text, w.tester.token, w.tester.session, w.h1, w.h2)
		}
		if z := r.taskRows()["z"]; z.state != record.TaskRunning {
			t.Fatalf("when a's tester ran again for its pass that %s made stale, z stood %+v: want it started beside that run, since a passed its own steps", w.h2, z)
		}
	}
	w.zTester, w.zStep = r.nextStep("z's tester")
	if w.zStep.task != "z" || w.zStep.phase != string(phase.Testing) || w.zStep.place != 1 {
		if queued {
			t.Fatalf("after the approval, the daemon gave task %s's %s step %d by %s while a's tester was in a turn of its own: want z's tester, a's run again queued at the tester's claim",
				w.zStep.task, w.zStep.phase, w.zStep.place, w.zTester.token)
		}
		t.Fatalf("beside a's tester's run again, the daemon gave task %s's %s step %d: want z's tester at step 1", w.zStep.task, w.zStep.phase, w.zStep.place)
	}
	if a := r.stepOf("z", phase.Testing, 1).tasks["a"]; a.state != record.TaskRunning || !a.open || !r.rerunsStale("a") {
		t.Fatalf("when z's tester first ran, a stood %+v, marked as running a step again: %t; want a running its tester again, that run open: z starts once a's last step passed, beside the rerun",
			a, r.rerunsStale("a"))
	}
	return w
}

// failAByZ is z's tester failing a at the head of z's branch, which its join made and which holds
// H2, through the completion route, and ending its turn; it answers that head.
func (r *tasksRig) failAByZ(w rerunBesideZ) string {
	t := r.t
	t.Helper()
	joined := r.repo.Head(t, w.zStep.branch)
	if !r.ancestor(w.h2, joined) {
		t.Fatalf("z's tester reads %s, which does not hold %s, the head a's last step passed at", joined, w.h2)
	}
	failed := api.HandoffCompleteRequest{Summary: zFailure, Commit: joined, Verdict: "fail", FailedTasks: []string{"a"}}
	failed.HandoffID, failed.HandoffVersion = r.writeHandoff(w.zTester.session, "test")
	if status, body := r.complete(w.zTester, failed); status != http.StatusOK {
		t.Fatalf("z's tester's failure of a at %s while a's tester runs again = %d %s, want 200", joined, status, body)
	}
	w.zTester.endTurn()
	return joined
}

// assertRerunEndedAtReturn fails unless z's failure of a at joined returned a once, to its
// implementer, holding z at its gate, and ended a's tester's run again as a stop ends a step: its
// record ended stopped, returning nowhere, under the tester's claim and session; the tester told
// once, on its role topic, that the run ended and why; and the tester's pass still at H1.
func (r *tasksRig) assertRerunEndedAtReturn(w rerunBesideZ, joined string) {
	t := r.t
	t.Helper()
	var pass, place int
	if err := r.st.Pool().QueryRow(context.Background(), `select pass, position from plan_tasks where issue = $1 and task = 'a'
		and generation = (select max(generation) from plan_tasks where issue = $1)`, r.key).Scan(&pass, &place); err != nil {
		t.Fatalf("read the returns of a: %v", err)
	}
	rows := r.taskRows()
	if a := rows["a"]; a.state != record.TaskRunning || place != 1 || pass != 1 || r.rerunsStale("a") {
		t.Fatalf("after z's tester failed a at %s, a stands %+v at step %d with %d returns, marked as running a step again: %t; want it running at its implementer's step 1 with one return, unmarked",
			joined, a, place, pass, r.rerunsStale("a"))
	}
	if z := rows["z"]; z.state != record.TaskRunning || z.wait != record.StepWaitAttestation {
		t.Fatalf("after z's tester failed a, z stands %+v: want it waiting at its gate for a to pass again", z)
	}
	if read := r.passRead("a", 2); read != w.h1 {
		t.Fatalf("after a's return, a's tester's pass reads %q, want %s: the step keeps the pass its run again was to replace", read, w.h1)
	}
	r.waitSteps("the end of a's tester's run again at a's return", func(got stepRecordsRead) error {
		again := taskStepRecord(got, "a", 2, 2)
		if again.EndedAt == nil || again.Result != "stopped" || again.ReturnedTo != nil {
			return fmt.Errorf("a's tester's run again reads %+v: want it ended stopped, returning nowhere", again)
		}
		if again.Agent != string(w.tester.token) || again.Session != w.tester.session {
			return fmt.Errorf("a's tester's run again names agent %s in session %s: want the tester's claim %s in its session %s",
				again.Agent, again.Session, w.tester.token, w.tester.session)
		}
		return nil
	})
	testwait.Eventually(t, "a's tester told that the return ended its run again", func() bool { return len(r.rerunEndedMessages(w.tester)) > 0 })
	if told := r.rerunEndedMessages(w.tester); len(told) != 1 || !strings.Contains(told[0].Message, "task a returned to step 1") ||
		!strings.Contains(told[0].Message, zFailure) || !strings.Contains(told[0].Message, "RERUN_ENDED") {
		t.Fatalf("a's tester was told %+v: want one message that its run again ended, as task a returned to step 1 for z's report %q, and that Legion takes no report of it (RERUN_ENDED)",
			told, zFailure)
	}
}

// reworkAfterRerunEnded walks a's rework after the return that ended its tester's run again, and
// the issue to its close: a's implementer, in its own claim and session, told z's report, pushes
// H3; a's tester takes step 2 on H3 in its own claim and session, not told that it runs again, and
// passes there; and the walk goes on until the issue is done. tests is how many steps of a's tester
// the walk took by then, the run again among them where its agent took it.
func (r *tasksRig) reworkAfterRerunEnded(w rerunBesideZ, tests int) {
	t := r.t
	t.Helper()
	fixer, fix := r.nextStep("a's implementer after z's failure")
	if fix.task != "a" || fix.phase != string(phase.Implementing) || fix.place != 1 || fixer.token != w.implementer.token ||
		fixer.session != w.implementer.session || !strings.Contains(fix.text, zFailure) {
		t.Fatalf("after z's tester failed a, the daemon gave task %s's %s step %d by %s in session %s, told %q: want a's implementer at step 1, in its claim %s and session %s, told z's report %q",
			fix.task, fix.phase, fix.place, fixer.token, fixer.session, fix.text, w.implementer.token, w.implementer.session, zFailure)
	}
	r.workStep(fixer, fix)
	h3 := r.lasts["a"]
	again, step := r.nextStep("a's tester on a's rework")
	if step.task != "a" || step.phase != string(phase.Testing) || step.place != 2 || again.token != w.tester.token ||
		again.session != w.tester.session || strings.Contains(step.text, "of task a runs again") {
		t.Fatalf("after a's implementer pushed its rework %s, the daemon gave task %s's %s step %d by %s in session %s, told %q: want a's tester at step 2, in its claim %s and session %s, on the rework and not on the run the return ended",
			h3, step.task, step.phase, step.place, again.token, again.session, step.text, w.tester.token, w.tester.session)
	}
	r.workStep(again, step)
	if read := r.passRead("a", 2); read != h3 {
		t.Fatalf("after a's tester passed the rework, its pass reads %q, want %s, the head that holds the rework", read, h3)
	}
	number := r.openPullOf(w.zStep.branch)
	r.walkOn(nil)
	if implements, tested, reviews, zTests := r.took("a", phase.Implementing), r.took("a", phase.Testing), r.took("a", phase.Reviewing), r.took("z", phase.Testing); implements != 2 ||
		tested != tests || reviews != 2 || zTests != 2 {
		t.Fatalf("the walk ran a's implementer %d times, its tester %d times, its reviewer %d times and z's tester %d times: want 2, %d, 2 and 2. The steps taken: %v",
			implements, tested, reviews, zTests, tests, r.walkedLines())
	}
	r.githubMu.Lock()
	merge := r.merged[number]
	r.githubMu.Unlock()
	if number == 0 || !r.ancestor(h3, merge) {
		t.Fatalf("z's merge %q of pull request #%d does not hold %s, the head a's rework passed at", merge, number, h3)
	}
}

// rerunEndedMessages is each message on c's role topic that tells it a return ended its run again
// of a's step 2 (workflow's endStaleRerun).
func (r *tasksRig) rerunEndedMessages(c *stepClaimant) []listenerPublish {
	r.t.Helper()
	var told []listenerPublish
	for _, message := range r.notices.acceptedOn(notify.RoleTopicPrefix + string(c.token)) {
		if strings.Contains(message.Message, "Legion ended your run of step 2 of task a") {
			told = append(told, message)
		}
	}
	return told
}

// taskStepRecord is the record of attempt of step place of task in read, the zero record where it
// holds none.
func taskStepRecord(read stepRecordsRead, task string, place, attempt int) stepRecordRead {
	for _, of := range read.Tasks {
		if of.Task != task {
			continue
		}
		for _, step := range of.Steps {
			if step.Kind == "step" && step.Step == place && step.Attempt == attempt {
				return step
			}
		}
	}
	return stepRecordRead{}
}

// beginOwnTurn begins a turn of c's agent's own, on no task the daemon sent, as ownTurn begins
// one, and returns once the daemon holds the claim working: a task the daemon gives the claim
// meanwhile waits at it until the claim is idle (supervise's deliverLater).
func (c *stepClaimant) beginOwnTurn() {
	c.r.t.Helper()
	c.send(shimwire.AgentStart{})
	c.waitState(supervise.StateWorking)
}

// endOwnTurn ends the turn beginOwnTurn began, as ownTurn ends one: its model's answer, the
// turn's report, then its agent_end. It waits for nothing after, since the claim's next task may
// be sent at once.
func (c *stepClaimant) endOwnTurn() {
	c.r.t.Helper()
	c.answer()
	c.mu.Lock()
	sh := c.sh
	c.mu.Unlock()
	c.reportActivity(c.r.d, sh, claim.BackgroundWork{})
	c.send(shimwire.AgentEnd{})
}
