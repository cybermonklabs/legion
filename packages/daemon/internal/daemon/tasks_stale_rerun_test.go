package daemon

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A pass a step gave its task stands until a later commit of the task's work makes it stale, and
// the step then runs again, in its agent's session, before the task merges (root R24). Task a runs
// `implementer tester reviewer` and merges, on the issue's own branch. Its implementer pushes H1
// and completes, and its tester passes at H1. Its reviewer pushes one commit that changes no
// behavior, a note of wording beside a's work (H2), completes at H2, the route proving on GitHub
// that H2 holds H1, and a person approves H2 once the daemon's read of the pull request after that
// completion holds it there. No merger starts: the next step the daemon gives is a's tester again,
// on its own claim and in its own session, told that its step runs again and to read what changed
// from H1 to H2. Its report at H1, a head other than H2, is refused 409 RERUN_COMMIT_PUSHED; its
// pass at H2 is taken. a then reaches its merge, which holds H2, the walk having run the tester
// twice and the reviewer once.
//
// The fault it catches is a merge on a pass a later commit made stale (its control: workflow's
// passStale returning false, under which the approval takes a to its merge once a's head is read,
// and the check after the approval fails with "after a's reviewer pushed <H2> and approved it, the
// next step the daemon gave is task a's retro step ..." or "... task a's merging step ...").
func TestATestersPassAReviewersCommitMadeStaleRunsAgainBeforeTheMerge(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	r.giveTasksPlan(tasksPlan{order: []string{"a"}, steps: map[string]string{"a": "implementer tester reviewer"}})
	r.openGate(phase.Implementing)
	starts := r.takeStarts("a")
	implemented, _ := taskStepOf(starts["a"].prompt)
	r.workStep(starts["a"].agent, implemented)
	h1 := r.lasts["a"]

	tester, tested := r.nextStep("a's tester")
	if tested.task != "a" || tested.phase != string(phase.Testing) || tested.place != 2 {
		t.Fatalf("after a's implementer pushed %s, the daemon gave task %s's %s step %d: want a's tester at step 2", h1, tested.task, tested.phase, tested.place)
	}
	r.workStep(tester, tested)
	if read := r.passRead("a", 2); read != h1 {
		t.Fatalf("a's tester's pass read %q, want %s, the head a's implementer pushed", read, h1)
	}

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

	retester, retest := r.nextStep("a's tester again")
	if retest.task != "a" || retest.phase != string(phase.Testing) || retest.place != 2 || retester.token != tester.token || retester.session != tester.session {
		t.Fatalf("after a's reviewer pushed %s and approved it, the next step the daemon gave is task %s's %s step %d by %s in session %s: want a's tester again at step 2, in its claim %s and session %s",
			h2, retest.task, retest.phase, retest.place, retester.token, retester.session, tester.token, tester.session)
	}
	for _, want := range []string{"Step 2 of task a runs again", "read what changed from " + h1 + " to " + h2, "pushes no commit"} {
		if !strings.Contains(retest.text, want) {
			t.Fatalf("the start of a's tester again is told %q: want it to carry %q", retest.text, want)
		}
	}

	stale := api.HandoffCompleteRequest{Summary: "every criterion holds", Verdict: "pass", Commit: h1}
	stale.HandoffID, stale.HandoffVersion = r.writeHandoff(retester.session, "test")
	if status, body := r.complete(retester, stale); status != http.StatusConflict || !strings.Contains(body, "RERUN_COMMIT_PUSHED") {
		t.Fatalf("the pass of a's tester again at %s, a head other than %s, = %d %s, want 409 RERUN_COMMIT_PUSHED", h1, h2, status, body)
	}
	if read := r.passRead("a", 2); read != h1 {
		t.Fatalf("after its refused report, a's tester's pass reads %q, want %s: the refusal records nothing", read, h1)
	}
	r.workStep(retester, retest)
	if read := r.passRead("a", 2); read != h2 {
		t.Fatalf("after a's tester passed again, its pass reads %q, want %s", read, h2)
	}

	r.walkOn(nil)
	if tests, reviews, merges := r.took("a", phase.Testing), r.took("a", phase.Reviewing), r.took("a", phase.Merging); tests != 2 || reviews != 1 || merges != 1 {
		t.Fatalf("the walk of a ran its tester %d times, its reviewer %d times and its merger %d times: want 2, 1 and 1. The steps taken: %v",
			tests, reviews, merges, r.walkedLines())
	}
	r.githubMu.Lock()
	merge := r.merged[number]
	r.githubMu.Unlock()
	if !r.ancestor(h2, merge) {
		t.Fatalf("a's merge %s does not hold %s, the head its tester passed again", merge, h2)
	}
}

// The owner's stop of a task while one of its steps runs again for a stale pass ends that run as a
// stop ends a step (root R24, R16), through the real routes. Task a runs `implementer tester
// reviewer` and merges, on the issue's own branch, and walks as the test above walks it until its
// tester runs again from H1 to H2, the task marked as standing at a step that runs again
// (plan_tasks.reruns_stale). Its owner then stops a (POST /legion/v1/tasks/stop) while the tester is
// in the turn of that run. The run ends stopped, its record naming the tester's claim and session,
// and the mark ends with it. The tester's report of that run at H2, made in the same turn, is
// refused 409 TASK_STOPPED and records nothing: its pass still reads H1. Once that turn ends, the
// daemon suspends the tester's claim, which keeps its session. A later version of the plan that
// changes a's text alone starts a again at its first step, and the walk runs its steps in order:
// the implementer pushes H3, the tester passes H3 in its own session, the reviewer reviews H3, none
// of them told that its step runs again, and a's merge holds H3.
//
// The fault it catches is a stop that leaves the mark of the run it ended (its control: StopTask's
// update without `reruns_stale = false`, under which the check after the stop fails with "after the
// owner stopped a, plan_tasks.reruns_stale of a reads true ...").
func TestAStopOfATaskWhoseStepRunsAgainEndsThatRunAndItsRestartWalksTheStepsInOrder(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	artifact := r.document("plan.md", r.planText(tasksPlan{order: []string{"a"}, steps: map[string]string{"a": "implementer tester reviewer"}}))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register_plan of %s's version 1 = %d %s, want 200", r.key, status, body)
	}
	r.openGate(phase.Implementing)
	starts := r.takeStarts("a")
	implemented, _ := taskStepOf(starts["a"].prompt)
	r.workStep(starts["a"].agent, implemented)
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
	retester, retest := r.nextStep("a's tester again")
	if retest.task != "a" || retest.phase != string(phase.Testing) || retest.place != 2 || retester.token != tester.token ||
		retester.session != tester.session || !strings.Contains(retest.text, "Step 2 of task a runs again") || !r.rerunsStale("a") {
		t.Fatalf("after a's reviewer pushed %s and approved it, the daemon gave task %s's %s step %d by %s in session %s, told %q, with a marked as running a step again: %t; want a's tester again at step 2, in its claim %s and session %s, a marked",
			h2, retest.task, retest.phase, retest.place, retester.token, retester.session, retest.text, r.rerunsStale("a"), tester.token, tester.session)
	}

	if status, body := r.d.request(http.MethodPost, "/legion/v1/tasks/stop", map[string]any{
		"grantId": r.worker(claim.RoleArchitect).grant(), "issue": r.key, "task": "a"}, false); status != http.StatusOK || r.taskStates()["a"] != record.TaskStopped {
		t.Fatalf("stop_task of a while its tester runs again = %d %s and a stands %s, want 200 and a stopped", status, body, r.taskStates()["a"])
	}
	r.holds(r.key, record.HoldTaskStopped)
	if r.rerunsStale("a") {
		t.Fatal("after the owner stopped a, plan_tasks.reruns_stale of a reads true: want the mark ended with the run the stop ended")
	}
	r.waitSteps("the end of a's tester's run again", func(got stepRecordsRead) error {
		first, again := got.find("step", 2, 1), got.find("step", 2, 2)
		if again.EndedAt == nil || again.Result != "stopped" || again.ReturnedTo != nil {
			return fmt.Errorf("a's tester's run again reads %+v: want it ended stopped, returning nowhere", again)
		}
		if again.Agent != string(tester.token) || again.Session != tester.session || first.Agent != again.Agent || first.Session != again.Session {
			return fmt.Errorf("a's tester's run again names agent %s in session %s, and its first run agent %s in session %s: want both the tester's claim %s in its session %s",
				again.Agent, again.Session, first.Agent, first.Session, tester.token, tester.session)
		}
		return nil
	})

	late := api.HandoffCompleteRequest{Summary: "every criterion holds at the head the task named", Verdict: "pass", Commit: h2}
	late.HandoffID, late.HandoffVersion = r.writeHandoff(retester.session, "test")
	if status, body := r.complete(retester, late); status != http.StatusConflict || !strings.Contains(body, "TASK_STOPPED") {
		t.Fatalf("the tester's report of its stopped run again at %s = %d %s, want 409 TASK_STOPPED", h2, status, body)
	}
	if read, state := r.passRead("a", 2), r.taskStates()["a"]; read != h1 || state != record.TaskStopped {
		t.Fatalf("after the refused report, a's tester's pass reads %q and a stands %s: want its pass at %s, as before the stop, and a stopped", read, state, h1)
	}
	retester.endTurn()
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the step_stop of a's tester", func() bool {
		last := r.d.claim(tester.token)
		return last.State == string(supervise.StateSuspended) && last.SuspendedBy == string(supervise.SuspendedByDaemon)
	})
	if session := r.d.claim(tester.token).Session; session != tester.session {
		t.Fatalf("the stopped tester's claim records session %q, want %s, the session of its runs", session, tester.session)
	}
	// The tester's next launch, which a's restart asks for, is met as a new pane (attach).
	r.ended[tester.token] = true

	r.editPlan(artifact, map[string]any{"op": "replace", "find": "Write a.txt, the work of task a.",
		"with": "Write a.txt, the work of task a, and keep its wording."}, 2)
	if status, body := r.registerPlan(artifact, 2); status != http.StatusOK {
		t.Fatalf("register_plan of version 2, which changes stopped a's text alone, = %d %s, want 200", status, body)
	}
	for _, want := range []struct {
		at    phase.Phase
		place int
	}{{phase.Implementing, 1}, {phase.Testing, 2}, {phase.Reviewing, 3}} {
		c, step := r.nextStep(fmt.Sprintf("a's step %d after its restart", want.place))
		if marked := r.rerunsStale("a"); step.task != "a" || step.phase != string(want.at) || step.place != want.place ||
			strings.Contains(step.text, "of task a runs again") || marked {
			t.Fatalf("after a's restart, the daemon gave task %s's %s step %d, told %q, with a marked as running a step again: %t; want a's %s step %d, not told that it runs again, a unmarked",
				step.task, step.phase, step.place, step.text, marked, want.at, want.place)
		}
		if want.at == phase.Testing && (c.token != tester.token || c.session != tester.session) {
			t.Fatalf("after a's restart, its tester runs in claim %s and session %s: want its claim %s and session %s", c.token, c.session, tester.token, tester.session)
		}
		r.workStep(c, step)
	}
	h3 := r.lasts["a"]
	if read := r.passRead("a", 2); read != h3 || h3 == h2 {
		t.Fatalf("after a's restart, its tester's pass reads %q: want %s, the head its implementer pushed again", read, h3)
	}
	r.walkOn(nil)
	if implements, tests, reviews, merges := r.took("a", phase.Implementing), r.took("a", phase.Testing), r.took("a", phase.Reviewing), r.took("a", phase.Merging); implements != 2 ||
		tests != 3 || reviews != 2 || merges != 1 {
		t.Fatalf("the walk of a ran its implementer %d times, its tester %d times, its reviewer %d times and its merger %d times: want 2, 3, 2 and 1. The steps taken: %v",
			implements, tests, reviews, merges, r.walkedLines())
	}
	r.githubMu.Lock()
	merge := r.merged[number]
	r.githubMu.Unlock()
	if !r.ancestor(h3, merge) {
		t.Fatalf("a's merge %s does not hold %s, the head its restarted steps passed", merge, h3)
	}
}

// pushWording is the reviewer of step's task pushing one commit that changes no behavior onto its
// task's branch, and answers that commit, which GitHub then holds as the branch's head. It works in
// the directory its task names: on the issue's own branch that is the reviewer's own clone, which
// the reviewer's role-init makes in a pod (workspace.ReviewRequestFor) and the rig's pod does not,
// so it makes it where it is not there yet, a clone of the repository at the branch's head. There
// it brings the branch up to origin, writes a note of wording beside the task's work, commits it
// and pushes the branch.
func (r *tasksRig) pushWording(step taskStep) string {
	t := r.t
	t.Helper()
	if step.dir == "" {
		t.Fatalf("the reviewer of task %s is told no directory: %q", step.task, step.text)
	}
	if _, err := os.Stat(r.local(r.key, step.dir)); errors.Is(err, fs.ErrNotExist) {
		if err := os.MkdirAll(r.local(r.key, path.Dir(step.dir)), 0o755); err != nil {
			t.Fatal(err)
		}
		r.inPod(path.Dir(step.dir), "clone", "--quiet", r.repo.Dir(), path.Base(step.dir))
		r.inPod(step.dir, "checkout", "--quiet", "-B", step.branch, "origin/"+step.branch)
	} else if err != nil {
		t.Fatal(err)
	}
	r.inPod(step.dir, "fetch", "--quiet", "origin")
	r.inPod(step.dir, "merge", "--quiet", "--ff-only", "origin/"+step.branch)
	note := filepath.Join(r.local(r.key, step.dir), step.task+"-wording.md")
	if err := os.WriteFile(note, []byte("Task "+step.task+" writes "+step.task+".txt.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.inPod(step.dir, "add", "--all")
	r.inPod(step.dir, "commit", "--quiet", "-m", r.key+": the wording of task "+step.task)
	r.inPod(step.dir, "push", "--quiet", "origin", "HEAD:refs/heads/"+step.branch)
	pushed := r.inPod(step.dir, "rev-parse", "HEAD")
	if head := r.repo.Head(t, step.branch); head != pushed {
		t.Fatalf("GitHub holds %s at %s after the reviewer of task %s pushed %s from %s", step.branch, head, step.task, pushed, step.dir)
	}
	return pushed
}

// passRead is the head the step at position of task read at its pass of the task's own work, as
// the store holds that step's evidence now; "" where it holds no pass.
func (r *tasksRig) passRead(task string, position int) string {
	r.t.Helper()
	var head string
	if err := r.st.Pool().QueryRow(context.Background(), `select coalesce(max(read_head), '') from task_attestations
		where issue = $1 and task = $2 and attester = $2 and position = $3 and verdict = 'pass'`, r.key, task, position).Scan(&head); err != nil {
		r.t.Fatalf("read the pass of step %d of task %s: %v", position, task, err)
	}
	return head
}

// rerunsStale is whether the store marks task as standing at a step of its own that runs again for
// a stale pass (plan_tasks.reruns_stale, record.PlanTask.RerunsStale), at the plan's latest
// generation.
func (r *tasksRig) rerunsStale(task string) bool {
	r.t.Helper()
	var marked bool
	if err := r.st.Pool().QueryRow(context.Background(), `select reruns_stale from plan_tasks where issue = $1 and task = $2
		and generation = (select max(generation) from plan_tasks where issue = $1)`, r.key, task).Scan(&marked); err != nil {
		r.t.Fatalf("read the stale rerun mark of task %s of %s: %v", task, r.key, err)
	}
	return marked
}

// A deployment's attesters can precede its implementer, unlike builtin tester
// and reviewer steps. This walk registers checker prober implementer, using the
// deployment-role fixture without renaming any agent. The first failure returns
// nothing; the existing rerun walk reads it again after implementation passes.
// Every state change uses the real routes; SQL here only observes their result.
//
// Controls: disable transition's unreturned exception (no prober starts), remove
// staleStepPass's fail branch (the next step after implementation is not checker),
// or remove the unreturned rerun's Pass increment (the second failure counts 0).
func TestAnOwnAttesterBeforeImplementationContinuesAndRunsAgainThroughTheDaemon(t *testing.T) {
	t.Parallel()
	proof := newLiveProofOn(t, workflowNATS(t))
	proof.cfg.Roles = deploymentRoles(t)
	r := newTasksPodRig(t, &proof, false)
	oldHead := r.repo.Head(t, "main")
	prepared := r.repo.Commit(t, "main", map[string]string{"prepared.txt": "the prepared branch\n"}, "prepare the branch")
	r.ownerStepsRig = seededOwnerStepsRig(t, proof, startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{}, nil)
	r.boot()
	r.registerArchitects()
	architect := r.worker(claim.RoleArchitect)
	architect.walksSteps.Store(true)
	architect.turnsAtArrival.Store(true)
	r.keepSessionFile(r.key, architect.session)
	r.giveTasksPlan(tasksPlan{order: []string{"a"}, steps: map[string]string{"a": "checker prober implementer"}})
	r.openGate(phase.Step)
	checker, first := r.nextStep("a's initial checker")
	if checker.role != deploymentChecker || first.place != 1 || first.phase != string(phase.Step) {
		t.Fatalf("the first step = %s %+v: want checker's step 1", checker.role, first)
	}
	var joined, passed string
	if err := r.st.Pool().QueryRow(context.Background(), `select joined_head, passed_head from plan_tasks where issue = $1 and task = 'a'
		and generation = (select max(generation) from plan_tasks where issue = $1)`, r.key).Scan(&joined, &passed); err != nil {
		t.Fatalf("read the branch preparation's head: %v", err)
	}
	if joined != prepared || passed != "" {
		t.Fatalf("before any implementation, a reads joined %q, passed %q: want GitHub's prepared head %s and no implementation pass", joined, passed, prepared)
	}
	wrong := api.HandoffCompleteRequest{Summary: "a read of the head before branch preparation", Verdict: "fail", Commit: oldHead}
	if status, body := r.complete(checker, wrong); status != http.StatusConflict || !strings.Contains(body, "ATTESTATION_OLD_HEAD") {
		t.Fatalf("the initial checker at an old head = %d %s: want 409 ATTESTATION_OLD_HEAD", status, body)
	}
	const firstReport = "the initial checker finds that a has no implementation yet"
	if status, body := r.complete(checker, api.HandoffCompleteRequest{Summary: firstReport, Verdict: "fail", Commit: prepared}); status != http.StatusOK {
		t.Fatalf("the initial checker's failure = %d %s: want 200", status, body)
	}
	checker.endTurn()
	prober, second := r.nextStep("a's prober with the checker's failed report")
	if prober.role != deploymentProber || second.place != 2 || !strings.Contains(second.text, firstReport) {
		t.Fatalf("after the initial own failure, the daemon gave %s %+v: want prober's step 2 with %q", prober.role, second, firstReport)
	}
	if count, place := r.returnsOf("a"); count != 0 || place != 2 || r.passRead("a", 1) != "" {
		t.Fatalf("after the initial own failure, a stands at %d with %d returns and pass %q: want step 2, no return and no pass", place, count, r.passRead("a", 1))
	}
	if status, body := r.complete(prober, api.HandoffCompleteRequest{Summary: "the prober also finds missing work", Verdict: "fail", Commit: prepared}); status != http.StatusOK {
		t.Fatalf("the initial prober's failure = %d %s: want 200", status, body)
	}
	prober.endTurn()
	implementer, implementation := r.nextStep("a's implementer after its attesters")
	if implementation.place != 3 || implementation.phase != string(phase.Implementing) {
		t.Fatalf("after the attesters failed, next step = %+v: want implementation step 3", implementation)
	}
	r.workStep(implementer, implementation)
	h1 := r.lasts["a"]
	again, reread := r.nextStep("a's first failed attester again")
	if again.token != checker.token || again.session != checker.session || reread.place != 1 ||
		!strings.Contains(reread.text, "earlier failure returned nothing") || !strings.Contains(reread.text, h1) {
		t.Fatalf("after implementation passed, next step = %s/%s %+v: want checker again in %s/%s at %s", again.token, again.session, reread, checker.token, checker.session, h1)
	}
	const secondReport = "the checker still finds work missing on its run again"
	if status, body := r.complete(again, api.HandoffCompleteRequest{Summary: secondReport, Verdict: "fail", Commit: h1}); status != http.StatusOK {
		t.Fatalf("the checker's failure in its run again = %d %s: want 200", status, body)
	}
	again.endTurn()
	proberAgain, retry := r.nextStep("the prober after the failed run again")
	if proberAgain.token != prober.token || proberAgain.session != prober.session || retry.place != 2 || !strings.Contains(retry.text, secondReport) {
		t.Fatalf("after the rerun failed, next step = %s/%s %+v: want prober again with %q", proberAgain.token, proberAgain.session, retry, secondReport)
	}
	if count, place := r.returnsOf("a"); count != 1 || place != 2 || r.rerunsStale("a") || r.passRead("a", 1) != "" {
		t.Fatalf("the failed run again left a at %d with %d returns, marked %t, pass %q: want step 2, one return, unmarked and no pass", place, count, r.rerunsStale("a"), r.passRead("a", 1))
	}
	if status, body := r.complete(proberAgain, api.HandoffCompleteRequest{Summary: "the prober passes the work", Verdict: "pass", Commit: h1}); status != http.StatusOK {
		t.Fatalf("the prober's pass = %d %s: want 200", status, body)
	}
	proberAgain.endTurn()
	implementer, implementation = r.nextStep("a's implementer for rework")
	r.workStep(implementer, implementation)
	h2 := r.lasts["a"]
	for _, want := range []struct {
		agent *stepClaimant
		place int
	}{{checker, 1}, {prober, 2}} {
		agent, step := r.nextStep(fmt.Sprintf("a's step %d again at its reworked head", want.place))
		if agent.token != want.agent.token || agent.session != want.agent.session || step.place != want.place {
			t.Fatalf("the ordered rerun at %s gave %s/%s %+v: want step %d in %s/%s", h2, agent.token, agent.session, step, want.place, want.agent.token, want.agent.session)
		}
		if status, body := r.complete(agent, api.HandoffCompleteRequest{Summary: "the attester passes the reworked head", Verdict: "pass", Commit: h2}); status != http.StatusOK {
			t.Fatalf("step %d's pass of the reworked head = %d %s: want 200", want.place, status, body)
		}
		agent.endTurn()
	}
	r.walkOn(nil)
	if count, _ := r.returnsOf("a"); count != 1 || r.took("a", phase.Step) != 6 || r.took("a", phase.Implementing) != 2 ||
		r.passRead("a", 1) != h2 || r.passRead("a", 2) != h2 {
		t.Fatalf("the finished walk counts %d returns, %d deployment steps, %d implementations, passes %q/%q: want 1, 6, 2 and %s", count,
			r.took("a", phase.Step), r.took("a", phase.Implementing), r.passRead("a", 1), r.passRead("a", 2), h2)
	}
}
