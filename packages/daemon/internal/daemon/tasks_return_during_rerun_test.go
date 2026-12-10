// The whole-daemon tests of a return that lands on a task while a step of it runs again for a
// stale pass (dispatch://INFRA-3570/spec R24), the cases of the check c-returns-together
// (dispatch://INFRA-6539/artifact/verification-md#b-c-returns-together) that this release
// reaches, on the tasks rig (tasksRig, tasks_rig_test.go): every report goes through the
// completion route, and every commit is pushed to the repository behind the rig's GitHub.
//
// Four walk one plan (rerunReturnPlan): a runs `implementer tester reviewer` and z, `tester`,
// needs a, so z's tester attests a, and z merges. a's implementer pushes H1, a's tester passes H1,
// and a's reviewer pushes a note of wording (H2) and a person approves H2, which passes a's last
// step with its tester's pass stale. The check's fourth case walks its second plan with one sink
// added (sharedReworkPlan), one more case walks that plan with a tester after a's implementer
// (passedReworkPlan), and one walks rerunReturnPlan with a second reader of a at another head
// (heldEndedPlan). The check's own first plan, whose task 1 has a tester between two
// implementation steps, needs a rule this release does not hold yet.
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

// Two failures at one head return their task once, after each run that read that head reported,
// with every report (root R24), the check's first case on rerunReturnPlan. a's last step passes at
// H2 with its tester's pass of H1 stale: z starts beside a's tester's run again, which a's tester
// begins in its own session. z's tester fails a at the head it read, which holds H2, while that run
// is at work: the return waits. a stands at its tester's step 2, its run again open and marked, no
// return counted, and z waits at its gate. a's tester then fails a at H2 in that run: a returns
// once, to its implementer, the earliest step either report names, with one return counted, and
// that run ends failed, returning to step 1. a's implementer, in its own session, is told both
// reports, and no other step of a starts: it pushes its rework (H3), a's tester runs at step 2 on H3
// in its own session, not told that it runs again, z's tester reads a again, and the issue closes,
// z's merge holding H3.
//
// The faults it catches, each with its one-site control and the line the test fails at:
//   - z waiting for a's rerun (workflow's needsDone reading `row.State == record.TaskPassed` in
//     place of `stored.PassedOwnSteps(row)`): "when a's tester ran again for its pass that <H2>
//     made stale, z stood ...: want it started beside that run";
//   - the check's first mutation, the returns of one time applied one by one (holdsReturn's first
//     test reading `if true {`, so no run holds a return): z's failure returns a at once and ends
//     a's run again, and the test fails at "after z's tester failed a at <head> while a's tester ran
//     again at <H2>, a stands ... at step 1 with 1 returns ...: want it held at step 2";
//   - the held report left out of the return (transition's `reason += "The return carries ..."`
//     line removed): "after z's tester failed a, the daemon gave task a's implementing step 1 ...
//     told ...: want ... told the report ... a's tester ...".
func TestTwoFailuresAtTheHeadAStaleRerunReadsReturnTheTaskOnceWithBothReports(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	w := r.walkToRerunBesideZ(false)
	joined := r.failAByZ(w)
	r.assertReturnHeld(w, joined)

	own := api.HandoffCompleteRequest{Summary: aFailure, Verdict: "fail", Commit: w.h2}
	own.HandoffID, own.HandoffVersion = r.writeHandoff(w.tester.session, "test")
	if status, body := r.complete(w.retester, own); status != http.StatusOK {
		t.Fatalf("a's tester's failure of a at %s in its run again, which held z's failure, = %d %s, want 200", w.h2, status, body)
	}
	w.retester.endTurn()
	if pass, place := r.returnsOf("a"); r.taskRows()["a"].state != record.TaskRunning || place != 1 || pass != 1 || r.rerunsStale("a") {
		t.Fatalf("after both failures of a at %s, a stands %+v at step %d with %d returns: want it running at its implementer's step 1 with one return, unmarked",
			w.h2, r.taskRows()["a"], place, pass)
	}
	r.waitSteps("the end of a's tester's run again at its own failure", func(got stepRecordsRead) error {
		again := taskStepRecord(got, "a", 2, 2)
		if again.EndedAt == nil || again.Result != "failed" || again.ReturnedTo == nil || *again.ReturnedTo != 1 {
			return fmt.Errorf("a's tester's run again reads %+v: want it ended failed, returning to step 1", again)
		}
		return nil
	})
	// The return names the tester's own report by its handoff (startReport) and carries z's whole.
	r.reworkAfterRerunEnded(w, 3, zFailure, "Handoff commit: "+w.h2)
}

// aFailure is the summary of a's tester's failure of a in its run again.
const aFailure = "a's tester finds that a.txt no longer reads as its pass of H1 did: a fails"

// returnsOf is task's count of returns and the place it stands at, as the store holds them now.
func (r *tasksRig) returnsOf(task string) (pass, place int) {
	r.t.Helper()
	if err := r.st.Pool().QueryRow(context.Background(), `select pass, position from plan_tasks where issue = $1 and task = $2
		and generation = (select max(generation) from plan_tasks where issue = $1)`, r.key, task).Scan(&pass, &place); err != nil {
		r.t.Fatalf("read the returns of %s: %v", task, err)
	}
	return pass, place
}

// assertReturnHeld fails unless z's failure of a at joined, which holds H2, waits for a's tester's
// run again at H2, which its agent began: a stands at its tester's step 2, that run open and
// marked, no return counted, and z waits at its gate.
func (r *tasksRig) assertReturnHeld(w rerunBesideZ, joined string) {
	t := r.t
	t.Helper()
	if pass, place := r.returnsOf("a"); r.taskRows()["a"].state != record.TaskRunning || place != 2 || pass != 0 || !r.taskRows()["a"].open || !r.rerunsStale("a") {
		t.Fatalf("after z's tester failed a at %s while a's tester ran again at %s, a stands %+v at step %d with %d returns, marked as running a step again: %t; want it held at step 2, its run again open and marked, no return counted",
			joined, w.h2, r.taskRows()["a"], place, pass, r.rerunsStale("a"))
	}
	if z := r.taskRows()["z"]; z.state != record.TaskRunning || z.wait != record.StepWaitAttestation {
		t.Fatalf("after z's tester failed a, z stands %+v: want it waiting at its gate", z)
	}
}

// A return that a run again held is made once that run passes (root R24), on rerunReturnPlan. As in
// the check's first case, z's tester fails a at the head it read, which holds H2, while a's tester's
// run again at H2 is at work: the return waits, a at its tester's step 2 with no return counted.
// a's tester then passes a at H2 in that run: its pass is recorded at H2 and the run ends passed,
// and a, whose last step passed again, returns once, to its implementer, step 1, with z's report,
// one return counted, while z waits at its gate. a's implementer, in its own session, pushes its
// rework (H3), a's tester runs at step 2 on H3 in its own session, not told that it runs again,
// z's tester reads a again, and the issue closes, z's merge holding H3.
//
// The fault it catches, with its one-site control and the line the test fails at: the held return
// never made once nothing holds it (settleAttestations' `gave, err := e.returnHeld(ctx, tx, *issue,
// stored, evidence)` reading `gave, err := false, error(nil)`): the settle passes a's last step
// again and z reads a again, z's failure given to nobody, and the test fails at "after a's tester
// passed a at <H2> in its run again, which held z's failure, a stands {state:passed ...} at step 3
// with 0 returns ...: want it running at its implementer's step 1 with one return, unmarked".
func TestAReturnARunAgainHeldIsMadeOnceThatRunPasses(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	w := r.walkToRerunBesideZ(false)
	joined := r.failAByZ(w)
	r.assertReturnHeld(w, joined)

	passed := api.HandoffCompleteRequest{Summary: "every criterion holds at the head the task named", Verdict: "pass", Commit: w.h2}
	passed.HandoffID, passed.HandoffVersion = r.writeHandoff(w.tester.session, "test")
	if status, body := r.complete(w.retester, passed); status != http.StatusOK {
		t.Fatalf("a's tester's pass of a at %s in its run again, which held z's failure, = %d %s, want 200", w.h2, status, body)
	}
	w.retester.endTurn()
	if pass, place := r.returnsOf("a"); r.taskRows()["a"].state != record.TaskRunning || place != 1 || pass != 1 || r.rerunsStale("a") {
		t.Fatalf("after a's tester passed a at %s in its run again, which held z's failure, a stands %+v at step %d with %d returns, marked as running a step again: %t; want it running at its implementer's step 1 with one return, unmarked",
			w.h2, r.taskRows()["a"], place, pass, r.rerunsStale("a"))
	}
	if z := r.taskRows()["z"]; z.state != record.TaskRunning || z.wait != record.StepWaitAttestation {
		t.Fatalf("after a's return for z's held failure, z stands %+v: want it waiting at its gate for a to pass again", z)
	}
	if read := r.passRead("a", 2); read != w.h2 {
		t.Fatalf("after a's tester passed a in its run again, its pass reads %q, want %s, the head that run read up to", read, w.h2)
	}
	r.waitSteps("the end of a's tester's run again at its pass", func(got stepRecordsRead) error {
		again := taskStepRecord(got, "a", 2, 2)
		if again.EndedAt == nil || again.Result != "passed" || again.ReturnedTo != nil {
			return fmt.Errorf("a's tester's run again reads %+v: want it ended passed, returning nowhere", again)
		}
		return nil
	})
	r.reworkAfterRerunEnded(w, 3, zFailure)
}

// An owner's stop of a task whose run again holds a failure of it ends that run and withdraws no
// finding (root R16, R17, R24): the start of the task's first step, when a later version of the
// plan starts it again, carries the held report, once. On rerunReturnPlan, z's tester fails a at
// the head it read, which holds H2, while a's tester's run again at H2 is at work: the return waits
// (assertReturnHeld). The owner then stops a (POST /legion/v1/tasks/stop): a stands stopped with no
// return counted and unmarked, z still waits at its gate, a's tester's run again ends stopped,
// returning nowhere, and once its turn ends the daemon suspends the tester's claim. A later version
// of the plan that changes a's text alone starts a again at its first step: a's implementer, in its
// own claim, is told that version's reason and z's report, once. The walk then goes on to the close,
// and no other step it took was told z's report; a's implementer ran twice, and z's tester twice.
//
// The fault it catches, with its one-site control and the line the test fails at: the held failure
// left behind at the stop (startAtFirstStep's `carried, err := e.heldAtStop(ctx, tx, issue, s.plan,
// s.walk.Task)` reading `carried, err := "", error(nil)`): "after a's restart, the daemon gave task
// a's implementing step 1 ..., told ...: want a's implementer at step 1, in its claim ..., told the
// restart's reason and z's report ... once".
func TestAStopWhileARunAgainHoldsAFailureCarriesItIntoTheTasksRestart(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	w := r.walkToRerunBesideZ(false)
	joined := r.failAByZ(w)
	r.assertReturnHeld(w, joined)

	if status, body := r.d.request(http.MethodPost, "/legion/v1/tasks/stop", map[string]any{
		"grantId": r.worker(claim.RoleArchitect).grant(), "issue": r.key, "task": "a"}, false); status != http.StatusOK || r.taskStates()["a"] != record.TaskStopped {
		t.Fatalf("stop_task of a while its tester's run again holds z's failure = %d %s and a stands %s, want 200 and a stopped", status, body, r.taskStates()["a"])
	}
	if pass, _ := r.returnsOf("a"); pass != 0 || r.rerunsStale("a") {
		t.Fatalf("after the owner stopped a, a counts %d returns, marked as running a step again: %t; want no return counted and the mark ended", pass, r.rerunsStale("a"))
	}
	if z := r.taskRows()["z"]; z.state != record.TaskRunning || z.wait != record.StepWaitAttestation {
		t.Fatalf("after the owner stopped a, z stands %+v: want it still waiting at its gate, its failure of a standing", z)
	}
	r.waitSteps("the end of a's tester's run again at a's stop", func(got stepRecordsRead) error {
		again := taskStepRecord(got, "a", 2, 2)
		if again.EndedAt == nil || again.Result != "stopped" || again.ReturnedTo != nil {
			return fmt.Errorf("a's tester's run again reads %+v: want it ended stopped, returning nowhere", again)
		}
		return nil
	})
	w.retester.endTurn()
	testwait.Eventually(t, "the step_stop of a's tester", func() bool {
		last := r.d.claim(w.tester.token)
		return last.State == string(supervise.StateSuspended) && last.SuspendedBy == string(supervise.SuspendedByDaemon)
	})
	// The tester's next launch, which a's restart asks for, is met as a new pane (attach).
	r.ended[w.tester.token] = true

	r.editPlan(w.artifact, map[string]any{"op": "replace", "find": "Write a.txt, the work of task a.",
		"with": "Write a.txt, the work of task a, and keep its wording."}, 2)
	if status, body := r.registerPlan(w.artifact, 2); status != http.StatusOK {
		t.Fatalf("register_plan of version 2, which changes stopped a's text alone, = %d %s, want 200", status, body)
	}
	const restarted = "the owner gave version 2 of the plan while task a was stopped"
	fixer, fix := r.nextStep("a's implementer at a's restart")
	if fix.task != "a" || fix.phase != string(phase.Implementing) || fix.place != 1 || fixer.token != w.implementer.token ||
		!strings.Contains(fix.text, restarted) || strings.Count(fix.text, zFailure) != 1 {
		t.Fatalf("after a's restart, the daemon gave task %s's %s step %d by %s, told %q: want a's implementer at step 1, in its claim %s, told the restart's reason %q and z's report %q once",
			fix.task, fix.phase, fix.place, fixer.token, fix.text, w.implementer.token, restarted, zFailure)
	}
	r.workStep(fixer, fix)
	r.walkOn(nil)
	told := 0
	for _, step := range r.walked {
		if strings.Contains(step.text, zFailure) {
			told++
		}
	}
	if implements, zTests := r.took("a", phase.Implementing), r.took("z", phase.Testing); told != 1 || implements != 2 || zTests != 2 {
		t.Fatalf("the walk told z's report in %d steps, ran a's implementer %d times and z's tester %d times: want 1, 2 and 2. The steps taken: %v",
			told, implements, zTests, r.walkedLines())
	}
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
	r.reworkAfterRerunEnded(w, 2, zFailure)
}

// rerunReturnPlan is the plan of the four cases of a run again: a, `implementer tester reviewer`,
// which z needs, and z, `tester`, which attests a and merges.
var rerunReturnPlan = tasksPlan{order: []string{"a", "z"}, needs: map[string][]string{"z": {"a"}},
	steps: map[string]string{"a": "implementer tester reviewer", "z": "tester"}}

// zFailure is the summary of z's tester's failure of a, which a's return carries to a's implementer.
const zFailure = "z's tester finds that a.txt does not hold what z reads: a fails"

// rerunBesideZ is what walkToRerunBesideZ leaves: the plan's document (artifact), a's implementer
// and tester, the heads a's implementer (h1) and reviewer (h2) pushed, the tester's agent as it took
// its run again (retester, nil where that run's start waits at its claim), and z's tester with the
// step it took.
type rerunBesideZ struct {
	artifact                      string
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
	artifact := r.giveTasksPlan(rerunReturnPlan)
	r.openGate(phase.Implementing)
	starts := r.takeStarts("a")
	implemented, _ := taskStepOf(starts["a"].prompt)
	w := rerunBesideZ{artifact: artifact, implementer: starts["a"].agent}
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

// reworkAfterRerunEnded walks a's rework after its return, and the issue to its close: a's
// implementer, in its own claim and session, told each report of told, pushes H3; a's tester takes
// step 2 on H3 in its own claim and session, not told that it runs again, and passes there; and the
// walk goes on until the issue is done. tests is how many steps of a's tester the walk took by
// then, the run again among them where its agent took it.
func (r *tasksRig) reworkAfterRerunEnded(w rerunBesideZ, tests int, told ...string) {
	t := r.t
	t.Helper()
	fixer, fix := r.nextStep("a's implementer after z's failure")
	carried := true
	for _, report := range told {
		carried = carried && strings.Contains(fix.text, report)
	}
	if fix.task != "a" || fix.phase != string(phase.Implementing) || fix.place != 1 || fixer.token != w.implementer.token ||
		fixer.session != w.implementer.session || !carried {
		t.Fatalf("after z's tester failed a, the daemon gave task %s's %s step %d by %s in session %s, told %q: want a's implementer at step 1, in its claim %s and session %s, told the reports %q",
			fix.task, fix.phase, fix.place, fixer.token, fixer.session, fix.text, w.implementer.token, w.implementer.session, told)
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

// sharedReworkPlan is the check's second plan, a `implementer`, b `implementer`, t `tester` that
// needs a, and r `reviewer` that needs a and b, with z, `tester`, which needs t and r: this release
// merges one task of an issue, and t and r are each a task no task needs, so the plan names z as
// its one task that merges.
var sharedReworkPlan = tasksPlan{order: []string{"a", "b", "t", "r", "z"},
	needs: map[string][]string{"t": {"a"}, "r": {"a", "b"}, "z": {"t", "r"}},
	steps: map[string]string{"a": "implementer", "b": "implementer", "t": "tester", "r": "reviewer", "z": "tester"}}

// The reports of t's tester and r's reviewer, which fail a.
const (
	tFailure = "t's tester finds that a.txt does not hold what t reads: a fails"
	rFailure = "r's reviewer finds that a.txt breaks what b.txt needs: a fails"
)

// A failure of a task at an old head, which lands on the rework of an earlier return of that task,
// shares that rework (root R24), the check's fourth case. a's and b's implementers push A1 and B1;
// t's tester and r's reviewer start and read them. t's tester fails a, and a returns to its
// implementer, one return counted. While that implementer works, r's reviewer fails a at the head
// it read, which holds A1, and a person requests changes there: the report is taken, a returns no
// second time, its implementer's step does not start again and its count of returns stays 1, and
// a's implementer gets one message on its role topic that holds r's report. a's implementer then
// pushes A2 in its own session, and t's tester and r's reviewer each run again, each told that a
// moved from A1 to A2; the issue closes.
//
// The faults it catches, each with its one-site control and the line the test fails at:
//   - the report of an old head refused (record's CompletionInputs with its `joined := ...` line
//     reading `joined := false`): "r's reviewer's failure of a at <head>, the head it read, while
//     a's rework is under way = 409 ... ATTESTATION_INPUT_RUNNING ...: want 200";
//   - the check's fourth mutation, a second return made for a report that lands on rework under way
//     (returnAttested's `if !stored.PassedOwnSteps(input) {` reading `if false {`): "after r's
//     reviewer failed a while a's rework was under way, a stands ... at step 1 with 2 returns ...:
//     want one return";
//   - the check's fifth mutation, the report of that shared return kept from the agent of the
//     rework (shareRework's `return e.enqueue(...)` replaced by `_ = body` and `return nil`): the
//     wait "a's implementer told r's report on its role topic" gives up.
func TestAFailureThatLandsOnAnEarlierReturnsReworkSharesItAndReachesItsAgent(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	r.giveTasksPlan(sharedReworkPlan)
	r.openGate(phase.Implementing)
	starts := r.takeStarts("a", "b")
	for _, id := range []string{"a", "b"} {
		step, _ := taskStepOf(starts[id].prompt)
		r.workStep(starts[id].agent, step)
	}
	a1 := r.lasts["a"]
	var tester, reviewer *stepClaimant
	var tested, reviewed taskStep
	for tester == nil || reviewer == nil {
		c, step := r.nextStep("t's tester and r's reviewer")
		switch {
		case step.task == "t" && step.place == 1 && tester == nil:
			tester, tested = c, step
		case step.task == "r" && step.place == 1 && reviewer == nil:
			reviewer, reviewed = c, step
		default:
			t.Fatalf("once a and b passed, the daemon gave task %s's %s step %d: want t's tester and r's reviewer", step.task, step.phase, step.place)
		}
	}

	tHead := r.repo.Head(t, tested.branch)
	tFails := api.HandoffCompleteRequest{Summary: tFailure, Commit: tHead, Verdict: "fail", FailedTasks: []string{"a"}}
	tFails.HandoffID, tFails.HandoffVersion = r.writeHandoff(tester.session, "test")
	if status, body := r.complete(tester, tFails); status != http.StatusOK {
		t.Fatalf("t's tester's failure of a at %s = %d %s, want 200", tHead, status, body)
	}
	tester.endTurn()
	fixer, fix := r.nextStep("a's implementer after t's failure")
	if fix.task != "a" || fix.phase != string(phase.Implementing) || fix.place != 1 || fixer.token != starts["a"].agent.token ||
		!strings.Contains(fix.text, tFailure) {
		t.Fatalf("after t's tester failed a, the daemon gave task %s's %s step %d by %s, told %q: want a's implementer, in its claim %s, told t's report",
			fix.task, fix.phase, fix.place, fixer.token, fix.text, starts["a"].agent.token)
	}

	rHead := r.repo.Head(t, reviewed.branch)
	if !r.ancestor(a1, rHead) {
		t.Fatalf("r's reviewer reads %s, which does not hold %s, the head a's implementer first pushed", rHead, a1)
	}
	rFails := api.HandoffCompleteRequest{Summary: rFailure, Commit: rHead, FailedTasks: []string{"a"}}
	rFails.HandoffID, rFails.HandoffVersion = r.writeHandoff(reviewer.session, "review")
	if status, body := r.complete(reviewer, rFails); status != http.StatusOK {
		t.Fatalf("r's reviewer's failure of a at %s, the head it read, while a's rework is under way = %d %s: want 200", rHead, status, body)
	}
	reviewer.endTurn()
	r.waitProcessed(r.personReviews(r.openPullOf(reviewed.branch), "CHANGES_REQUESTED", rHead))
	if pass, place := r.returnsOf("a"); r.taskRows()["a"].state != record.TaskRunning || place != 1 || pass != 1 || r.took("a", phase.Implementing) != 2 {
		t.Fatalf("after r's reviewer failed a while a's rework was under way, a stands %+v at step %d with %d returns, its implementer taken %d times: want one return, its implementer at step 1 taken twice",
			r.taskRows()["a"], place, pass, r.took("a", phase.Implementing))
	}
	if rRow := r.taskRows()["r"]; rRow.state != record.TaskRunning || rRow.wait != record.StepWaitAttestation {
		t.Fatalf("after r's reviewer failed a, r stands %+v: want it waiting at its gate", rRow)
	}
	shared := func() []listenerPublish {
		var told []listenerPublish
		for _, message := range r.notices.acceptedOn(notify.RoleTopicPrefix + string(fixer.token)) {
			if strings.Contains(message.Message, rFailure) {
				told = append(told, message)
			}
		}
		return told
	}
	testwait.Eventually(t, "a's implementer told r's report on its role topic", func() bool { return len(shared()) > 0 })
	if told := shared(); len(told) != 1 || !strings.Contains(told[0].Message, "Legion starts no second return") {
		t.Fatalf("a's implementer was told %+v: want one message that holds r's report and says Legion starts no second return", told)
	}

	r.workStep(fixer, fix)
	a2 := r.lasts["a"]
	var againT, againR bool
	for !againT || !againR {
		c, step := r.nextStep("t's tester and r's reviewer on a's rework")
		if (step.task != "t" && step.task != "r") || step.place != 1 || !strings.Contains(step.text, "task a moved from "+a1+" to "+a2) {
			t.Fatalf("after a's implementer pushed %s, the daemon gave task %s's %s step %d, told %q: want t's tester and r's reviewer again, each told that task a moved from %s to %s",
				a2, step.task, step.phase, step.place, step.text, a1, a2)
		}
		againT, againR = againT || step.task == "t", againR || step.task == "r"
		r.workStep(c, step)
	}
	r.walkOn(nil)
	if implements, tests, reviews := r.took("a", phase.Implementing), r.took("t", phase.Testing), r.took("r", phase.Reviewing); implements != 2 || tests != 2 || reviews != 2 {
		t.Fatalf("the walk ran a's implementer %d times, t's tester %d times and r's reviewer %d times: want 2, 2 and 2. The steps taken: %v",
			implements, tests, reviews, r.walkedLines())
	}
}

// passedReworkPlan is sharedReworkPlan with a tester after a's implementer, a `implementer tester`,
// so that a runs a later step of its own once its rework passed its implementation step.
var passedReworkPlan = tasksPlan{order: []string{"a", "b", "t", "r", "z"},
	needs: map[string][]string{"t": {"a"}, "r": {"a", "b"}, "z": {"t", "r"}},
	steps: map[string]string{"a": "implementer tester", "b": "implementer", "t": "tester", "r": "reviewer", "z": "tester"}}

// A failure of a task at an old head that lands after the rework of an earlier return passed the
// task's last implementation step again returns the task again (root R24, R7), on
// passedReworkPlan. a's and b's implementers push A1 and B1, and a's tester passes A1; t's tester
// and r's reviewer start and read them. t's tester fails a, and a returns to its implementer, one
// return counted. a's implementer pushes A2 in its own claim and session, which passes a's last
// implementation step and makes a's tester's pass of A1 stale, and a's tester takes step 2 on A2,
// a run again of a step whose pass went stale. While it works, r's reviewer fails a at the head it
// read, which holds A1 and not A2, and a person requests changes there: that rework is no longer
// under way, so the failure shares nothing. r waits at its gate, and a returns again, to its
// implementer, step 1, two returns counted. The return ends a's tester's run at step 2 as R16 ends
// a step: its record ends stopped, returning nowhere, under the tester's claim and session; the
// tester is told once, on its role topic, that the run ended and why; its report of that run is
// refused 409 RERUN_ENDED and records nothing, its pass still reading A1; and its claim keeps its
// session. a's implementer, in its own claim and session, told r's report, pushes A3; a's tester
// passes A3 at step 2 in its own claim and session; t's tester and r's reviewer each run again,
// told that a moved from A1 to A3; and the issue closes.
//
// The faults it catches, each with its one-site control and the line the test fails at:
//   - the failure left where it lands (returnAttested's `if !stored.PassedOwnSteps(input) &&
//     !passedSinceReturn(input, step) {` reading `if !stored.PassedOwnSteps(input) {`, which leaves
//     a task that runs a later step of its rework as it stands): "after r's reviewer failed a at
//     <head>, the head it read, while a's tester ran a's rework <A2>, a stands ... at step 2 with 1
//     returns: want it running at its implementer's step 1 with two returns";
//   - the review's rejection read against the input's head now rather than the head its step read
//     (rejectedAttestation's `source := task.JoinedInputs[id]` reading `source := ""`, so the
//     failure is read against the input's PassedHead): the request for changes waits, and the test
//     fails at "after r's reviewer failed a at <head> while a's tester ran a's rework <A2>, r stands
//     ...: want it waiting at its gate";
//   - the fence kept to a task marked as running a step again for a stale pass (openStaleRerun's
//     `!task.RerunsStale && !ownPassStale(task, step.place.Place, evidence)` reading
//     `!task.RerunsStale`), so the return's move ends the tester's run as it names it: "the end of
//     a's tester's run on a's rework at a's return never reached Dispatch: a's tester's run at step
//     2 on a's rework reads {... Result:failed ...}: want it ended stopped, returning nowhere ...".
func TestAFailureThatLandsAfterTheReworkPassedItsImplementationStepReturnsTheTaskAgain(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	r.giveTasksPlan(passedReworkPlan)
	r.openGate(phase.Implementing)
	starts := r.takeStarts("a", "b")
	for _, id := range []string{"a", "b"} {
		step, _ := taskStepOf(starts[id].prompt)
		r.workStep(starts[id].agent, step)
	}
	a1, implementer := r.lasts["a"], starts["a"].agent
	aTester, aTested := r.nextStep("a's tester")
	if aTested.task != "a" || aTested.phase != string(phase.Testing) || aTested.place != 2 {
		t.Fatalf("after a's implementer pushed %s, the daemon gave task %s's %s step %d: want a's tester at step 2", a1, aTested.task, aTested.phase, aTested.place)
	}
	r.workStep(aTester, aTested)
	var tester, reviewer *stepClaimant
	var tested, reviewed taskStep
	for tester == nil || reviewer == nil {
		c, step := r.nextStep("t's tester and r's reviewer")
		switch {
		case step.task == "t" && step.place == 1 && tester == nil:
			tester, tested = c, step
		case step.task == "r" && step.place == 1 && reviewer == nil:
			reviewer, reviewed = c, step
		default:
			t.Fatalf("once a and b passed, the daemon gave task %s's %s step %d: want t's tester and r's reviewer", step.task, step.phase, step.place)
		}
	}

	tHead := r.repo.Head(t, tested.branch)
	tFails := api.HandoffCompleteRequest{Summary: tFailure, Commit: tHead, Verdict: "fail", FailedTasks: []string{"a"}}
	tFails.HandoffID, tFails.HandoffVersion = r.writeHandoff(tester.session, "test")
	if status, body := r.complete(tester, tFails); status != http.StatusOK {
		t.Fatalf("t's tester's failure of a at %s = %d %s, want 200", tHead, status, body)
	}
	tester.endTurn()
	fixer, fix := r.nextStep("a's implementer after t's failure")
	if fix.task != "a" || fix.phase != string(phase.Implementing) || fix.place != 1 || fixer.token != implementer.token ||
		fixer.session != implementer.session || !strings.Contains(fix.text, tFailure) {
		t.Fatalf("after t's tester failed a, the daemon gave task %s's %s step %d by %s in session %s, told %q: want a's implementer, in its claim %s and session %s, told t's report",
			fix.task, fix.phase, fix.place, fixer.token, fixer.session, fix.text, implementer.token, implementer.session)
	}
	r.workStep(fixer, fix)
	a2 := r.lasts["a"]
	retester, retest := r.nextStep("a's tester on a's rework")
	if retest.task != "a" || retest.phase != string(phase.Testing) || retest.place != 2 || retester.token != aTester.token || retester.session != aTester.session {
		t.Fatalf("after a's implementer pushed its rework %s, the daemon gave task %s's %s step %d by %s in session %s: want a's tester at step 2, in its claim %s and session %s",
			a2, retest.task, retest.phase, retest.place, retester.token, retester.session, aTester.token, aTester.session)
	}

	rHead := r.repo.Head(t, reviewed.branch)
	if !r.ancestor(a1, rHead) || r.ancestor(a2, rHead) {
		t.Fatalf("r's reviewer reads %s: want a head that holds %s, the head a's implementer first pushed, and not %s, its rework", rHead, a1, a2)
	}
	rFails := api.HandoffCompleteRequest{Summary: rFailure, Commit: rHead, FailedTasks: []string{"a"}}
	rFails.HandoffID, rFails.HandoffVersion = r.writeHandoff(reviewer.session, "review")
	if status, body := r.complete(reviewer, rFails); status != http.StatusOK {
		t.Fatalf("r's reviewer's failure of a at %s, the head it read, while a's tester runs a's rework %s = %d %s: want 200", rHead, a2, status, body)
	}
	reviewer.endTurn()
	r.waitProcessed(r.personReviews(r.openPullOf(reviewed.branch), "CHANGES_REQUESTED", rHead))
	if rRow := r.taskRows()["r"]; rRow.state != record.TaskRunning || rRow.wait != record.StepWaitAttestation {
		t.Fatalf("after r's reviewer failed a at %s while a's tester ran a's rework %s, r stands %+v: want it waiting at its gate", rHead, a2, rRow)
	}
	if pass, place := r.returnsOf("a"); r.taskRows()["a"].state != record.TaskRunning || place != 1 || pass != 2 {
		t.Fatalf("after r's reviewer failed a at %s, the head it read, while a's tester ran a's rework %s, a stands %+v at step %d with %d returns: want it running at its implementer's step 1 with two returns",
			rHead, a2, r.taskRows()["a"], place, pass)
	}
	r.waitSteps("the end of a's tester's run on a's rework at a's return", func(got stepRecordsRead) error {
		run := taskStepRecord(got, "a", 2, 2)
		if run.EndedAt == nil || run.Result != "stopped" || run.ReturnedTo != nil || run.Agent != string(aTester.token) || run.Session != aTester.session {
			return fmt.Errorf("a's tester's run at step 2 on a's rework reads %+v: want it ended stopped, returning nowhere, under a's tester's claim %s in its session %s",
				run, aTester.token, aTester.session)
		}
		return nil
	})
	testwait.Eventually(t, "a's tester told that a's return ended its run on a's rework", func() bool { return len(r.rerunEndedMessages(aTester)) > 0 })
	// The return lands at step 1, before the tester's step 2, so the step runs again in its place.
	const againInPlace = "in its place, at the head that holds the rework, once the rework passes step 1, the implementation step before it"
	if told := r.rerunEndedMessages(aTester); len(told) != 1 || !strings.Contains(told[0].Message, "task a returned to step 1") ||
		!strings.Contains(told[0].Message, rFailure) || !strings.Contains(told[0].Message, "RERUN_ENDED") || !strings.Contains(told[0].Message, againInPlace) {
		t.Fatalf("a's tester was told %+v: want one message that its run ended, as task a returned to step 1 for r's report %q, that Legion takes no report of it (RERUN_ENDED), and that its step runs again %s",
			told, rFailure, againInPlace)
	}
	late := api.HandoffCompleteRequest{Summary: "every criterion holds at a's rework", Verdict: "pass", Commit: a2}
	late.HandoffID, late.HandoffVersion = r.writeHandoff(aTester.session, "test")
	if status, body := r.complete(retester, late); status != http.StatusConflict || !strings.Contains(body, "RERUN_ENDED") || !strings.Contains(body, againInPlace) {
		t.Fatalf("the tester's report of its run on a's rework at %s, which a's return ended, = %d %s: want 409 RERUN_ENDED saying that the step runs again %s",
			a2, status, body, againInPlace)
	}
	if read := r.passRead("a", 2); read != a1 {
		t.Fatalf("after the refused report, a's tester's pass reads %q, want %s: the step keeps the pass it had and the refusal records nothing", read, a1)
	}
	retester.endTurn()
	if session := r.d.claim(aTester.token).Session; session != aTester.session {
		t.Fatalf("after a's return ended its run on a's rework, the tester's claim records session %q, want %s", session, aTester.session)
	}

	refixer, refix := r.nextStep("a's implementer after r's failure")
	if refix.task != "a" || refix.phase != string(phase.Implementing) || refix.place != 1 || refixer.token != implementer.token ||
		refixer.session != implementer.session || !strings.Contains(refix.text, rFailure) {
		t.Fatalf("after r's reviewer failed a while a's tester ran its rework, the daemon gave task %s's %s step %d by %s in session %s, told %q: want a's implementer at step 1, in its claim %s and session %s, told r's report %q",
			refix.task, refix.phase, refix.place, refixer.token, refixer.session, refix.text, implementer.token, implementer.session, rFailure)
	}
	r.workStep(refixer, refix)
	a3 := r.lasts["a"]
	lastTester, lastTest := r.nextStep("a's tester on a's second rework")
	if lastTest.task != "a" || lastTest.phase != string(phase.Testing) || lastTest.place != 2 || lastTester.token != aTester.token || lastTester.session != aTester.session {
		t.Fatalf("after a's implementer pushed its second rework %s, the daemon gave task %s's %s step %d by %s in session %s: want a's tester at step 2, in its claim %s and session %s",
			a3, lastTest.task, lastTest.phase, lastTest.place, lastTester.token, lastTester.session, aTester.token, aTester.session)
	}
	r.workStep(lastTester, lastTest)
	var againT, againR bool
	for !againT || !againR {
		c, step := r.nextStep("t's tester and r's reviewer on a's second rework")
		if (step.task != "t" && step.task != "r") || step.place != 1 || !strings.Contains(step.text, "task a moved from "+a1+" to "+a3) {
			t.Fatalf("after a's tester passed %s, the daemon gave task %s's %s step %d, told %q: want t's tester and r's reviewer again, each told that task a moved from %s to %s",
				a3, step.task, step.phase, step.place, step.text, a1, a3)
		}
		againT, againR = againT || step.task == "t", againR || step.task == "r"
		r.workStep(c, step)
	}
	r.walkOn(nil)
	if implements, aTests, tests, reviews := r.took("a", phase.Implementing), r.took("a", phase.Testing), r.took("t", phase.Testing), r.took("r", phase.Reviewing); implements != 3 ||
		aTests != 3 || tests != 2 || reviews != 2 {
		t.Fatalf("the walk ran a's implementer %d times, a's tester %d times, t's tester %d times and r's reviewer %d times: want 3, 3, 2 and 2. The steps taken: %v",
			implements, aTests, tests, reviews, r.walkedLines())
	}
}

// heldEndedPlan is rerunReturnPlan with a second reader of a at another head: a runs `implementer
// tester reviewer`; z and w, each `tester`, need a, so each reads a's work at the head a's last step
// passed at (work:a); y, `tester`, needs w, so it attests a through w and reads a at its
// implementation's head alone, which no work:a names, as a task reaches an input through a task
// that implements none; and s, `tester`, needs z and y, the one task that merges.
var heldEndedPlan = tasksPlan{order: []string{"a", "z", "w", "y", "s"},
	needs: map[string][]string{"z": {"a"}, "w": {"a"}, "y": {"w"}, "s": {"z", "y"}},
	steps: map[string]string{"a": "implementer tester reviewer", "z": "tester", "w": "tester", "y": "tester", "s": "tester"}}

// yFailure is the summary of y's tester's failure of a, at the head of a's implementation.
const yFailure = "y's tester finds that a.txt does not hold what y reads through w: a fails"

// A failure that a run again held, whose run a return of the task at another head ends, shares
// the rework of that return (root R24: a run that ends as R16 ends a step holds nothing; a return
// that lands on a rework under way starts no second one), on heldEndedPlan. a's implementer pushes
// H1, a's tester passes H1, and a's reviewer pushes a note of wording (H2) and a person approves
// H2, which passes a's last step with its tester's pass stale. a's tester runs again from H1 to H2
// in its own session, and z and w start beside it, reading a's work at H2. z's tester fails a there
// while that run is at work: the return waits, a at step 2 with no return counted. w's tester
// passes a at H2, so y starts, reading a at H1. y's tester fails a at H1: that run reads another
// head and holds nothing, so a returns once, to its implementer, step 1, with y's report, one
// return counted, and the return ends a's tester's run again as R16 ends a step, its agent told
// why. z's failure, which that run held, then shares the rework: no second return and no second
// count, and a's implementer is told z's report once on its role topic. a's implementer pushes its
// rework (H3), every reader of a reads it again, and the issue closes, a's implementer having run
// twice.
//
// The fault it catches, with its one-site control and the line the test fails at: the held failure
// dropped when the run that held it ends (endStaleRerun's `return e.shareHeld(ctx, tx, issue,
// rerun)` reading `return nil`): the wait "a's implementer told z's held report on its role topic"
// gives up.
func TestAFailureARunAgainHeldSharesTheReworkOfTheReturnThatEndedThatRun(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	r.giveTasksPlan(heldEndedPlan)
	r.openGate(phase.Implementing)
	starts := r.takeStarts("a")
	implementer := starts["a"].agent
	implemented, _ := taskStepOf(starts["a"].prompt)
	r.workStep(implementer, implemented)
	h1 := r.lasts["a"]
	tester, tested := r.nextStep("a's tester")
	if tested.task != "a" || tested.phase != string(phase.Testing) || tested.place != 2 {
		t.Fatalf("after a's implementer pushed %s, the daemon gave task %s's %s step %d: want a's tester at step 2", h1, tested.task, tested.phase, tested.place)
	}
	r.workStep(tester, tested)
	reviewer, reviewed := r.nextStep("a's reviewer")
	if reviewed.task != "a" || reviewed.phase != string(phase.Reviewing) || reviewed.place != 3 {
		t.Fatalf("after a's tester passed %s, the daemon gave task %s's %s step %d: want a's reviewer at step 3", h1, reviewed.task, reviewed.phase, reviewed.place)
	}
	h2 := r.pushWording(reviewed)
	completed := api.HandoffCompleteRequest{Summary: "approved task a once its wording was fixed", Commit: h2}
	completed.HandoffID, completed.HandoffVersion = r.writeHandoff(reviewer.session, "review")
	if status, body := r.complete(reviewer, completed); status != http.StatusOK {
		t.Fatalf("the completion of a's reviewer at %s, the commit it pushed, = %d %s, want 200", h2, status, body)
	}
	reviewer.endTurn()
	number := r.openPullOf(reviewed.branch)
	testwait.Eventually(t, "the daemon's record of a's pull request at "+h2, func() bool {
		var head string
		if err := r.st.Pool().QueryRow(context.Background(), `select head_sha from pull_requests where issue = $1 and number = $2`, r.key, number).Scan(&head); err != nil {
			t.Fatalf("read the head of a's pull request #%d: %v", number, err)
		}
		return head == h2
	})
	r.waitProcessed(r.personReviews(number, "APPROVED", h2))

	var retester, zTester, wTester *stepClaimant
	var zStep, wStep taskStep
	for retester == nil || zTester == nil {
		c, step := r.nextStep("a's tester again and z's tester")
		switch {
		case step.task == "a" && step.phase == string(phase.Testing) && step.place == 2 && retester == nil:
			if c.token != tester.token || c.session != tester.session || !strings.Contains(step.text, "Step 2 of task a runs again") {
				t.Fatalf("after a person approved %s, the daemon gave a's step 2 by %s in session %s, told %q: want a's tester again, in its claim %s and session %s",
					h2, c.token, c.session, step.text, tester.token, tester.session)
			}
			retester = c
		case step.task == "z" && step.place == 1 && zTester == nil:
			zTester, zStep = c, step
		case step.task == "w" && step.place == 1 && wTester == nil:
			wTester, wStep = c, step
		default:
			t.Fatalf("after a person approved %s, the daemon gave task %s's %s step %d: want a's tester again, z's tester and w's tester", h2, step.task, step.phase, step.place)
		}
	}

	zHead := r.repo.Head(t, zStep.branch)
	if !r.ancestor(h2, zHead) {
		t.Fatalf("z's tester reads %s, which does not hold %s, the head a's last step passed at", zHead, h2)
	}
	zFails := api.HandoffCompleteRequest{Summary: zFailure, Commit: zHead, Verdict: "fail", FailedTasks: []string{"a"}}
	zFails.HandoffID, zFails.HandoffVersion = r.writeHandoff(zTester.session, "test")
	if status, body := r.complete(zTester, zFails); status != http.StatusOK {
		t.Fatalf("z's tester's failure of a at %s while a's tester runs again = %d %s, want 200", zHead, status, body)
	}
	zTester.endTurn()
	r.assertReturnHeld(rerunBesideZ{h2: h2}, zHead)

	if wTester == nil {
		wTester, wStep = r.nextStep("w's tester")
		if wStep.task != "w" || wStep.place != 1 {
			t.Fatalf("while a's tester ran again, the daemon gave task %s's %s step %d: want w's tester", wStep.task, wStep.phase, wStep.place)
		}
	}
	r.workStep(wTester, wStep)
	yTester, yStep := r.nextStep("y's tester")
	if yStep.task != "y" || yStep.place != 1 {
		t.Fatalf("after w's tester passed a, the daemon gave task %s's %s step %d: want y's tester", yStep.task, yStep.phase, yStep.place)
	}
	yHead := r.repo.Head(t, yStep.branch)
	yFails := api.HandoffCompleteRequest{Summary: yFailure, Commit: yHead, Verdict: "fail", FailedTasks: []string{"a"}}
	yFails.HandoffID, yFails.HandoffVersion = r.writeHandoff(yTester.session, "test")
	if status, body := r.complete(yTester, yFails); status != http.StatusOK {
		t.Fatalf("y's tester's failure of a at %s, which reads a at %s, while a's tester runs again at %s = %d %s, want 200", yHead, h1, h2, status, body)
	}
	yTester.endTurn()

	if pass, place := r.returnsOf("a"); r.taskRows()["a"].state != record.TaskRunning || place != 1 || pass != 1 || r.rerunsStale("a") {
		t.Fatalf("after y's tester failed a at %s while a's tester ran again at %s, a stands %+v at step %d with %d returns, marked as running a step again: %t; want it running at its implementer's step 1 with one return, unmarked",
			h1, h2, r.taskRows()["a"], place, pass, r.rerunsStale("a"))
	}
	for _, id := range []string{"z", "y"} {
		if row := r.taskRows()[id]; row.state != record.TaskRunning || row.wait != record.StepWaitAttestation {
			t.Fatalf("after a's return, %s stands %+v: want it waiting at its gate", id, row)
		}
	}
	shared := func() []listenerPublish {
		var told []listenerPublish
		for _, message := range r.notices.acceptedOn(notify.RoleTopicPrefix + string(implementer.token)) {
			if strings.Contains(message.Message, zFailure) {
				told = append(told, message)
			}
		}
		return told
	}
	testwait.Eventually(t, "a's implementer told z's held report on its role topic", func() bool { return len(shared()) > 0 })
	if told := shared(); len(told) != 1 || !strings.Contains(told[0].Message, "Legion starts no second return") {
		t.Fatalf("a's implementer was told %+v: want one message that holds z's report and says Legion starts no second return", told)
	}
	testwait.Eventually(t, "a's tester told that y's return ended its run again", func() bool { return len(r.rerunEndedMessages(tester)) > 0 })
	if told := r.rerunEndedMessages(tester); len(told) != 1 || !strings.Contains(told[0].Message, yFailure) {
		t.Fatalf("a's tester was told %+v: want one message that its run again ended, as a returned for y's report %q", told, yFailure)
	}
	retester.endTurn()

	fixer, fix := r.nextStep("a's implementer after y's failure")
	if fix.task != "a" || fix.phase != string(phase.Implementing) || fix.place != 1 || fixer.token != implementer.token ||
		fixer.session != implementer.session || !strings.Contains(fix.text, yFailure) {
		t.Fatalf("after y's tester failed a, the daemon gave task %s's %s step %d by %s in session %s, told %q: want a's implementer at step 1, in its claim %s and session %s, told y's report %q",
			fix.task, fix.phase, fix.place, fixer.token, fixer.session, fix.text, implementer.token, implementer.session, yFailure)
	}
	r.workStep(fixer, fix)
	r.walkOn(nil)
	if implements, zTests, yTests := r.took("a", phase.Implementing), r.took("z", phase.Testing), r.took("y", phase.Testing); implements != 2 || zTests != 2 || yTests != 2 {
		t.Fatalf("the walk ran a's implementer %d times, z's tester %d times and y's tester %d times: want 2, 2 and 2. The steps taken: %v",
			implements, zTests, yTests, r.walkedLines())
	}
	if told := shared(); len(told) != 1 {
		t.Fatalf("by the close, a's implementer was told z's report %d times on its role topic: want once", len(told))
	}
}
