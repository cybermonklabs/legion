package workflow

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// passedMiddle is LEGION-208's one task a, `implementer <middle> reviewer` of the agents
// implementer, middle and reviewer, on a run that selects task attestation, whose implementer passed
// at head-a and whose middle step, a testing step, passes a at head-a: a then stands at its
// reviewer's step, whose start was taken. A middle role Legion's own roles do not hold runs on a
// deployment that defines it (deploymentRoles).
func passedMiddle(t *testing.T, middle string) *attestationFixture {
	t.Helper()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer", middle, "reviewer"}, agents: []claim.Agent{"implementer", claim.Agent(middle), "reviewer"},
			state: record.TaskRunning, place: stepPlace(2)})
	if claim.IsDeploymentRole(claim.Role(middle)) {
		f.engine.cfg.Deployment = deploymentRoles()
	}
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		// seedTasks types a step by Legion's own roles alone; the middle step is a testing step.
		if _, err := tx.Exec(t.Context(), `update plan_steps set type = 'testing' where issue = $1 and task = 'a' and position = 2`, f.issue.Key); err != nil {
			return err
		}
		return f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "a", "head-a")
	})
	deliverStart(t, f.pool, f.issue.Key, "a", claim.Role(middle))
	mustTake(t, "a's "+middle+" passing a at head-a", f.complete("a", claim.Role(middle), claim.Agent(middle), "pass", "a-tested"))
	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleReviewer)
	return f
}

// reviewPushing is the run of the reviewer of f's task a, standing at its last step, that pushes
// reviewed, completes at that head with the ancestry read the route proves on GitHub, and approves
// it, which passes a's last step.
func reviewPushing(t *testing.T, f *attestationFixture, reviewed string) {
	t.Helper()
	pr := f.pulls["a"]
	pr.HeadSHA = reviewed
	seedPR(t, f.pool, pr)
	mustTake(t, "a's reviewer completing at the head it pushed",
		applyFactsRaw(t, f.pool, f.engine)("a-reviewed", provedCompletion(f, claim.RoleReviewer, "reviewer", "", reviewed, "a-reviewed")))
	approveTaskReview(t, f, "a", reviewed)
}

// approveTaskReview is the reviewer's own approval of approved, a head, on the pull request of f's task,
// which the round settles (settleRound) as the review event does: it fails unless the round moves
// the task.
func approveTaskReview(t *testing.T, f *attestationFixture, task, approved string) {
	t.Helper()
	onTask(t, f.pool, f.engine, f.issue.Key, task, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		row, err := f.engine.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
		if err != nil {
			return err
		}
		row.Decision = &record.ReviewDecision{State: "approved", Head: approved}
		if err := f.engine.store.PutPhase(ctx, tx, row); err != nil {
			return err
		}
		pr, err := f.engine.scopePullRequestRow(ctx, tx, s)
		if err != nil {
			return err
		}
		pulls, err := f.engine.roundPullsOn(ctx, tx, s, pr)
		if err != nil {
			return err
		}
		moved, err := f.engine.settleRound(ctx, tx, s, row, pulls, round{}, "the reviewer")
		if err != nil {
			return err
		}
		if !moved {
			t.Fatalf("task %s's reviewer's approval of %s moved nothing, want it to pass the review step", task, approved)
		}
		return nil
	})
}

// staleTesterWalk walks a's tester and reviewer (passedMiddle, reviewPushing) to the pass of a's
// last step at reviewed, a head a's tester never read.
func staleTesterWalk(t *testing.T, reviewed string) *attestationFixture {
	t.Helper()
	f := passedMiddle(t, "tester")
	reviewPushing(t, f, reviewed)
	return f
}

// provedCompletion is the completion of role's step of f's task a by agent, with verdict and report,
// at head, carrying the ancestry read the route proves on GitHub where head is not the head a's
// implementation passed at: that head holds a at head-a, for the run and the join attempt the step
// stands on.
func provedCompletion(f *attestationFixture, role claim.Role, agent claim.Agent, verdict, head, report string) intake.HandoffComplete {
	f.t.Helper()
	fact := completedBy(f.t, f.issue.Key, role, agent, "a", verdict)
	fact.Commit, fact.HandoffRecord = head, report
	run := taskRoleRun(f.t, f.pool, f.engine, f.issue.Key, "a", role)
	fact.Entry = run.Entry.Entry
	fact.AttestationRead = &intake.AttestationRead{Task: "a", Position: run.Ref.Position(), Entry: fact.Entry,
		Attempt: tasksOf(f.t, f.pool, f.engine, f.issue.Key)["a"].JoinAttempt, Head: head, Inputs: map[string]string{"a": "head-a"}}
	return fact
}

// assertTesterRunsAgain fails unless f's task a, whose tester passed it at head-a and whose last step
// passed at reviewed, stands at its tester's step again, marked as a step that runs again for a stale
// pass, with no return counted, no reviewer or merger started, and one start of its tester queued in
// the tester's own session whose task says that the step runs again, from which head to which, and
// that it pushes no commit.
func assertTesterRunsAgain(t *testing.T, f *attestationFixture, reviewed string) {
	t.Helper()
	a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]
	if a.State != record.TaskRunning || a.Place != stepPlace(2) || a.StepWait != record.StepWaitNone || !a.RerunsStale ||
		a.Counts.Pass != 0 || a.JoinedHead != reviewed {
		t.Fatalf("once a's last step passed at %s, a stands %+v: want it running at its tester's step again, marked as a stale rerun, with no return counted and its joined head %s",
			reviewed, a, reviewed)
	}
	starts := startsOfTask(t, f.pool, f.issue.Key, claim.RoleTester, "a")
	if len(starts) != 1 || starts[0].FreshSession || startClaim(t, f.issue.Key, starts[0]) != agentClaim(t, f.issue.Key, "tester") {
		t.Fatalf("once a's last step passed at %s, a's tester has the starts %+v: want one, in the session of the tester that passed a at head-a", reviewed, starts)
	}
	for _, want := range []string{"Step 2 of task a runs again", "read what changed from head-a to " + reviewed, "pushes no commit"} {
		if !strings.Contains(starts[0].Task, want) {
			t.Fatalf("the start of a's tester again is told %q: want it to carry %q", starts[0].Task, want)
		}
	}
	if reviewers, mergers := startsOfTask(t, f.pool, f.issue.Key, claim.RoleReviewer, "a"), startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "a"); len(reviewers) != 0 || len(mergers) != 0 {
		t.Fatalf("while a's tester runs again, a's reviewer has the starts %+v and its merger %+v: want neither started", reviewers, mergers)
	}
}

// The pass a step gave its own task stands until a later commit of the task's work makes it stale,
// and the step then runs again before the task merges (root R24, R13). Task a, `implementer tester
// reviewer`: its tester passes a at head-a, its reviewer's run pushes reviewed-a and passes a there.
// The approval does not take a to its merge: the tester runs again, in its own session, told it
// runs again from head-a to reviewed-a and that it pushes no commit, and no return is counted. A
// pass of that run at a head it pushed is refused RERUN_COMMIT_PUSHED, unspent, and records nothing.
// Its pass at reviewed-a takes a back to its last step, whose pass stands, and starts no reviewer: a
// waits at its gate, and its merger starts only once a's head is read, after the tester's pass
// stands again.
//
// The fault it catches is a merge on a pass a later commit made stale (its control: settleAttestations
// starting no rerun, or passStale answering false, under which the approval starts no tester and
// assertTesterRunsAgain fails with "once a's last step passed at reviewed-a, a stands ...").
func TestAStepWhosePassALaterStepsCommitMadeStaleRunsAgainBeforeTheMerge(t *testing.T) {
	t.Parallel()
	f := staleTesterWalk(t, "reviewed-a")
	assertTesterRunsAgain(t, f, "reviewed-a")

	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleTester)
	pushed := provedCompletion(f, claim.RoleTester, "tester", "pass", "pushed-by-the-rerun", "a-retested")
	result := applyFactsRaw(t, f.pool, f.engine)("a-retested-pushed", pushed)
	if result.Refusal == nil || result.Refusal.Code != "RERUN_COMMIT_PUSHED" || !result.Unspent {
		t.Fatalf("the rerun's pass at the head it pushed = %+v (refusal %+v): want it refused RERUN_COMMIT_PUSHED and left unspent", result, result.Refusal)
	}
	if tested, _ := evidenceOf(f.evidence(), "a", "a", 2); tested.ReadHead != "head-a" {
		t.Fatalf("after the refused pass, a's tester's evidence is %+v: want its pass at head-a, nothing recorded", tested)
	}
	mustTake(t, "a's tester passing a again at reviewed-a",
		applyFactsRaw(t, f.pool, f.engine)("a-retested", provedCompletion(f, claim.RoleTester, "tester", "pass", "reviewed-a", "a-retested")))
	a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]
	if a.State != record.TaskRunning || a.Place != stepPlace(3) || a.StepWait != record.StepWaitAttestation || a.RerunsStale || a.Counts.Pass != 0 {
		t.Fatalf("after the tester passed a again, a stands %+v: want it waiting at its reviewer's step for its gate, no rerun marked, no return counted", a)
	}
	if tested, _ := evidenceOf(f.evidence(), "a", "a", 2); tested.Verdict != "pass" || tested.ReadHead != "reviewed-a" {
		t.Fatalf("after the tester passed a again, its evidence is %+v: want its pass at reviewed-a", tested)
	}
	if reviewers, mergers := startsOfTask(t, f.pool, f.issue.Key, claim.RoleReviewer, "a"), startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "a"); len(reviewers) != 0 || len(mergers) != 0 {
		t.Fatalf("after the tester passed a again, before a's head is read, a's reviewer has the starts %+v and its merger %+v: want neither", reviewers, mergers)
	}
	proveTaskHead(t, f.pool, f.engine, f.issue.Key, "a")
	if mergers := startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "a"); len(mergers) != 1 {
		t.Fatalf("once a's tester passed it again at reviewed-a and a's head was read, a's merger has the starts %+v: want one", mergers)
	}
}

// A step of a task that attests another task's work runs again on that work once a later commit of
// it, which made the step's pass stale, passed the work's last step (root R24). Tasks a,
// `implementer reviewer`, and b, `implementer`, passed; c, `tester`, passed both at c's joined head;
// d, `tester`, needs c and fails a, which returns a to its implementer. c does not run again while a
// is repaired, nor at a's implementer's pass of fixed-a, since a's last step, its review, is still to
// pass. a's reviewer's approval passes a's last step: c goes back to its tester and waits for the
// join of a's new work, and at that join c's tester starts in its own session, told that task a
// moved from head-a to fixed-a.
//
// The fault it catches is a step that runs again on changed work not told what changed (its control:
// rejoinAttester's start reason without changedInputs, under which the last check fails with "the
// start of c's tester again is told ...: want it to name task a moved from head-a to fixed-a").
func TestAnAttesterOfAnotherTaskRunsAgainOnceThatTasksChangedWorkPassedItsLastStep(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskPassed, place: stepPlace(2)},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, needs: []string{"a", "b"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "d", steps: []string{"tester"}, agents: []claim.Agent{"tester-2"}, needs: []string{"c"}, state: record.TaskRunning, place: stepPlace(1)})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		for _, id := range []string{"a", "b"} {
			if err := f.engine.store.PutAttestation(t.Context(), tx, record.Attestation{Issue: f.issue.Key, Generation: 1, Task: id, Attester: "c",
				Position: 1, Entry: 1, SourceHead: "head-" + id, ReadHead: "head-c", Verdict: "pass", Report: "c-tested"}); err != nil {
				return err
			}
		}
		return nil
	})
	apply := applyFactsRaw(t, f.pool, f.engine)
	cStays := func(when string) {
		t.Helper()
		c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
		if starts := startsOfTask(t, f.pool, f.issue.Key, claim.RoleTester, "c"); c.State != record.TaskPassed || len(starts) != 0 {
			t.Fatalf("%s, c stands %+v with its tester's starts %+v: want c passed, its tester not started again", when, c, starts)
		}
	}

	deliverStart(t, f.pool, f.issue.Key, "d", claim.RoleTester)
	mustTake(t, "d's tester failing a", f.complete("d", claim.RoleTester, "tester-2", "fail", "d-failed-a", "a"))
	if a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]; a.State != record.TaskRunning || a.Place != stepPlace(1) || a.Counts.Pass != 1 {
		t.Fatalf("d's failure of a left a %+v: want it back at its implementer, one return counted", a)
	}
	cStays("while a is repaired")

	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleImplementer)
	pr := f.pulls["a"]
	pr.HeadSHA = "fixed-a"
	seedPR(t, f.pool, pr)
	fix := completedBy(t, f.issue.Key, claim.RoleImplementer, "implementer", "a", "")
	fix.Commit, fix.HandoffRecord = "fixed-a", "a-fixed"
	fix.Entry = taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", claim.RoleImplementer).Entry.Entry
	mustTake(t, "a's implementer passing fixed-a", apply("a-fixed", fix))
	if a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]; a.State != record.TaskRunning || a.Place != stepPlace(2) || a.PassedHead != "fixed-a" {
		t.Fatalf("a's implementer's pass of fixed-a left a %+v: want it at its review with fixed-a passed", a)
	}
	cStays("once a's implementer passed fixed-a, before a's last step passed")

	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleReviewer)
	reviewed := completedBy(t, f.issue.Key, claim.RoleReviewer, "reviewer", "a", "")
	reviewed.Commit, reviewed.HandoffRecord = "fixed-a", "a-reviewed"
	reviewed.Entry = taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", claim.RoleReviewer).Entry.Entry
	mustTake(t, "a's reviewer completing at fixed-a", apply("a-reviewed", reviewed))
	approveTaskReview(t, f, "a", "fixed-a")
	c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
	if c.State != record.TaskRunning || c.Place != stepPlace(1) || c.StepWait != record.StepWaitJoin {
		t.Fatalf("once a's last step passed at fixed-a, c stands %+v: want it back at its tester, waiting for the join of a's new work", c)
	}
	if starts := startsOfTask(t, f.pool, f.issue.Key, claim.RoleTester, "c"); len(starts) != 0 {
		t.Fatalf("c's tester started %+v before the join of a's new work: want none", starts)
	}

	cPull := f.pulls["c"]
	cPull.HeadSHA = "rejoined-c"
	seedPR(t, f.pool, cPull)
	mustTake(t, "c's join of a's new work", apply("c-rejoined", intake.TaskJoined{Issue: f.issue.Key, Generation: 1, Task: "c",
		Branch: c.BranchOf(f.issue.Key), Needs: c.Needs, Attempt: c.JoinAttempt, Head: "rejoined-c",
		SourceHeads: map[string]string{"a": "fixed-a", "b": "head-b"}, Inputs: map[string]string{"a": "fixed-a", "b": "head-b"}}))
	starts := startsOfTask(t, f.pool, f.issue.Key, claim.RoleTester, "c")
	if len(starts) != 1 || starts[0].FreshSession || startClaim(t, f.issue.Key, starts[0]) != agentClaim(t, f.issue.Key, "tester") {
		t.Fatalf("at the join of a's new work, c's tester has the starts %+v: want one, in the session of the tester that passed a", starts)
	}
	if !strings.Contains(starts[0].Task, "task a moved from head-a to fixed-a") {
		t.Fatalf("the start of c's tester again is told %q: want it to name task a moved from head-a to fixed-a", starts[0].Task)
	}
}

// A step that runs again for a stale pass and fails returns its task as any failure does (root R24,
// R7): a's tester, run again from head-a to reviewed-a (staleTesterWalk), fails a there, which
// returns a to its implementer, the last implementation step before the tester, counting one return
// and no more for the rerun, ends the rerun's mark, and starts a's implementer in its own session;
// no merger starts.
//
// The fault it catches is a rerun whose failure is taken as its pass (its control: transition's
// redirect of a rerun's pass without its !movedBack clause, so a failure's return, a move back, is
// redirected too, under which the failure takes a back to its gate with no return counted and the
// check fails with "a's tester's failure in its rerun left a ...: want it back at its implementer
// with one return counted").
func TestAStaleStepsRerunThatFailsReturnsItsTaskOnce(t *testing.T) {
	t.Parallel()
	f := staleTesterWalk(t, "reviewed-a")
	assertTesterRunsAgain(t, f, "reviewed-a")
	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleTester)
	mustTake(t, "a's tester failing a in its rerun",
		applyFactsRaw(t, f.pool, f.engine)("a-retest-failed", provedCompletion(f, claim.RoleTester, "tester", "fail", "reviewed-a", "a-retest-failed")))
	a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]
	starts := startsOfTask(t, f.pool, f.issue.Key, claim.RoleImplementer, "a")
	if a.State != record.TaskRunning || a.Place != stepPlace(1) || a.Counts.Pass != 1 || a.RerunsStale || len(starts) != 1 ||
		starts[0].FreshSession || startClaim(t, f.issue.Key, starts[0]) != agentClaim(t, f.issue.Key, "implementer") {
		t.Fatalf("a's tester's failure in its rerun left a %+v with its implementer's starts %+v: want it back at its implementer with one return counted, no rerun marked, and one start of its implementer in its own session",
			a, starts)
	}
	if mergers := startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "a"); len(mergers) != 0 {
		t.Fatalf("after the rerun failed, a's merger has the starts %+v: want none", mergers)
	}
}

// placeRun is one run of a step of task a as step_starts holds it (placeRuns): its count of starts,
// its mark, the number of the pull request it names and the commit it started at.
type placeRun struct {
	starts int64
	run    string
	number int
	commit string
}

// placeRuns is each run of step place of f's task a, by its count of starts, read in one query: a
// run that names no pull request reads the number 0, and one that names no start commit "".
func placeRuns(t *testing.T, f *attestationFixture, place int) []placeRun {
	t.Helper()
	rows, err := f.pool.Query(t.Context(), `select starts, run, coalesce(pr_number, 0), coalesce(start_commit, '') from step_starts
		where issue = $1 and task = 'a' and kind = 'step' and place = $2 order by starts`, f.issue.Key, place)
	if err != nil {
		t.Fatalf("read the runs of step %d of task a: %v", place, err)
	}
	runs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (placeRun, error) {
		var r placeRun
		err := row.Scan(&r.starts, &r.run, &r.number, &r.commit)
		return r, err
	})
	if err != nil {
		t.Fatalf("read the runs of step %d of task a: %v", place, err)
	}
	return runs
}

// A step that runs again for a stale pass starts on the pull request its task's branch has when it
// starts again, which its new run records, and an ended run keeps the one it named (root R24). Task
// a, `implementer tester reviewer`: its tester passes a at head-a and its reviewer approves head-a
// (staleTesterWalk), each run naming a's pull request #44, X, and ending with it, and a waits at its
// last step's gate. #45, Y, then opens from a's branch onto main, the issue's default branch, so it
// ranks first, and X closes. The merge of main forward onto head-a lands on Y at merged-forward-a
// (landMergeForward), which makes the tester's pass stale, and the tester runs again: its start
// names sjawhar/legion#45 and no other pull request, its new run records #45 and starts at
// merged-forward-a, Y's head, and the tester's ended run, which judged a at head-a, keeps #44. The
// rerun comes in a fact after the last step's run ended: a rerun the approval starts reads the run
// that approval ends, which each write of a pull request of the branch named the ranked one while
// it was open (record's nameRunsPullRequest), so there the two cannot differ.
//
// The fault it catches is a rerun's start composed on the pull request an ended run names:
// rerunStale reads its pull request through childrenHoldingTaskStart and scopePullRequest from the
// latest run of the place a stands at, its last step's ended run, which names X, so the start's
// task names sjawhar/legion#44 and its run starts at no commit (headOf of a pull request closed
// unmerged), while that run records #45 (record's insertRun ranks the branch's rows itself). Its
// control is that read: rerunStale handing its start the pull request the ended run names, under
// which the check of the start fails with "the start of a's tester again is told ...: want it to
// name sjawhar/legion#45 ...".
func TestAStaleStepsRerunStartsOnItsTasksPullRequestAndItsEndedRunKeepsTheOneItJudged(t *testing.T) {
	t.Parallel()
	f := staleTesterWalk(t, "head-a")
	seedPR(t, f.pool, record.PullRequest{State: record.PullRequestOpen, Issue: f.issue.Key, Repo: "sjawhar/legion", Number: 45,
		Branch: f.pulls["a"].Branch, Base: "main", HeadSHA: "head-a", Failing: []string{}})
	pulls := pullRequestsOf(t, f.pool, f.issue.Key)
	replaced := pulls[44]
	replaced.State = record.PullRequestClosed
	seedPR(t, f.pool, replaced)
	if reviews := placeRuns(t, f, 3); len(reviews) != 1 || reviews[0].run != string(record.RunEnded) || reviews[0].number != 44 {
		t.Fatalf("once #45 opened onto main and #44 closed while a waited at its gate, the runs of a's last step are %+v: want its one run ended, still naming #44, the premise of a rerun composed on an ended run's pull request",
			reviews)
	}
	f.pulls["a"] = pulls[45]
	landMergeForward(t, f, "head-a", "merged-forward-a", phase.Reviewing)
	assertTesterRunsAgain(t, f, "merged-forward-a")

	task := startsOfTask(t, f.pool, f.issue.Key, claim.RoleTester, "a")[0].Task
	if strings.Count(task, " Pull request: sjawhar/legion#45.") != 1 || strings.Count(task, " Pull request: ") != 1 {
		t.Fatalf("the start of a's tester again is told %q: want it to name sjawhar/legion#45, the pull request a's branch has now, once and no other pull request", task)
	}
	runs := placeRuns(t, f, 2)
	if len(runs) != 2 || runs[1].starts != 2 || runs[1].run != string(record.RunOpen) || runs[1].number != 45 || runs[1].commit != "merged-forward-a" {
		t.Fatalf("once a's tester runs again, the runs of its step are %+v: want a second, open, naming #45 and started at merged-forward-a, the head of #45", runs)
	}
	if runs[0].starts != 1 || runs[0].run != string(record.RunEnded) || runs[0].number != 44 {
		t.Fatalf("once a's tester runs again, its first run is %+v: want it ended, still naming #44, the pull request it judged a's work on", runs[0])
	}
}

// A forward merge of the base into a task makes the pass of each earlier step stale on this release
// (root R24): cleanMainMerge, the place where the read of a merge that resolved no conflict will
// exempt it, answers false for every later commit, a merge of main among them. a's reviewer's run
// merges main into a's branch (merge-of-main-into-a) and passes a there; a's tester, which passed a
// at head-a, runs again from head-a to that merge before a merges. Once cleanMainMerge reads a merge
// of the base that resolved no conflict, this test changes with it: that merge then makes no pass
// stale.
//
// The fault it catches is a later commit the rule passes over (its control: cleanMainMerge answering
// true, under which a's approval starts no tester and assertTesterRunsAgain fails with "once a's
// last step passed at merge-of-main-into-a, a stands ...").
func TestCleanMainMergeAnswersStaleSoAMergeOfMainRunsAnEarlierStepAgain(t *testing.T) {
	t.Parallel()
	f := staleTesterWalk(t, "merge-of-main-into-a")
	assertTesterRunsAgain(t, f, "merge-of-main-into-a")
	if cleanMainMerge(tasksOf(t, f.pool, f.engine, f.issue.Key)["a"], "head-a", "merge-of-main-into-a") {
		t.Fatal("cleanMainMerge exempted a merge of main from head-a: no read of a merge's conflicts exists on this release, so every later commit makes a pass stale")
	}
}

// A merge forward that lands while a step runs again for a stale pass moves the head the run reads
// up to (root R24): a's tester runs again from head-a to reviewed-a (staleTesterWalk) when the merge
// of main forward onto reviewed-a, asked of the implementer in testing, lands at merged-forward-a.
// The rerun now reads up to merged-forward-a: its report at reviewed-a, which the merge replaced, is
// refused HANDOFF_HEAD_MERGED_FORWARD, its report at a commit of its own is still refused
// RERUN_COMMIT_PUSHED, and its pass at merged-forward-a is taken. a's reviewer's pass read
// reviewed-a, so it went stale too: the reviewer, a's last step, runs again in its own session from
// reviewed-a to merged-forward-a, and once it passed again there and a's head was read, a's merger
// starts.
//
// The fault it catches is a rerun no report of which can pass once a merge forward landed (its
// control: moveJoinedHeadToLanded without its RerunsStale clause, under which the check after the
// landing fails with "once the merge forward landed at merged-forward-a, a stands ...: want its
// rerun reading up to that head").
func TestAForwardMergeThatLandsDuringARerunMovesTheHeadTheRerunReadsUpTo(t *testing.T) {
	t.Parallel()
	f := staleTesterWalk(t, "reviewed-a")
	assertTesterRunsAgain(t, f, "reviewed-a")
	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleTester)
	landMergeForward(t, f, "reviewed-a", "merged-forward-a", phase.Testing)
	if a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]; a.JoinedHead != "merged-forward-a" || !a.RerunsStale || a.Place != stepPlace(2) {
		t.Fatalf("once the merge forward landed at merged-forward-a, a stands %+v: want its rerun reading up to that head", a)
	}

	apply := applyFactsRaw(t, f.pool, f.engine)
	if result := apply("a-retested-old", provedCompletion(f, claim.RoleTester, "tester", "pass", "reviewed-a", "a-retested-old")); result.Refusal == nil ||
		result.Refusal.Code != "HANDOFF_HEAD_MERGED_FORWARD" {
		t.Fatalf("the rerun's pass at reviewed-a, which the merge replaced, = %+v (refusal %+v): want it refused HANDOFF_HEAD_MERGED_FORWARD", result, result.Refusal)
	}
	if result := apply("a-retested-own", provedCompletion(f, claim.RoleTester, "tester", "pass", "pushed-by-the-rerun", "a-retested-own")); result.Refusal == nil ||
		result.Refusal.Code != "RERUN_COMMIT_PUSHED" || !result.Unspent {
		t.Fatalf("the rerun's pass at a commit of its own = %+v (refusal %+v): want it refused RERUN_COMMIT_PUSHED and left unspent", result, result.Refusal)
	}
	mustTake(t, "a's tester passing a again at the head the merge forward left",
		apply("a-retested", provedCompletion(f, claim.RoleTester, "tester", "pass", "merged-forward-a", "a-retested")))
	a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]
	starts := startsOfTask(t, f.pool, f.issue.Key, claim.RoleReviewer, "a")
	if a.State != record.TaskRunning || a.Place != stepPlace(3) || a.StepWait != record.StepWaitNone || !a.RerunsStale || len(starts) != 1 ||
		starts[0].FreshSession || startClaim(t, f.issue.Key, starts[0]) != agentClaim(t, f.issue.Key, "reviewer") ||
		!strings.Contains(starts[0].Task, "Step 3 of task a runs again") || !strings.Contains(starts[0].Task, "read what changed from reviewed-a to merged-forward-a") {
		t.Fatalf("after a's tester passed a again at merged-forward-a, a stands %+v with its reviewer's starts %+v: want its reviewer, whose pass read reviewed-a, run again from reviewed-a to merged-forward-a in its own session, marked",
			a, starts)
	}
	if tested, _ := evidenceOf(f.evidence(), "a", "a", 2); tested.Verdict != "pass" || tested.ReadHead != "merged-forward-a" {
		t.Fatalf("after the merge forward, a's tester's evidence is %+v: want its pass at merged-forward-a", tested)
	}

	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleReviewer)
	mustTake(t, "a's reviewer completing again at merged-forward-a",
		apply("a-rereviewed", provedCompletion(f, claim.RoleReviewer, "reviewer", "", "merged-forward-a", "a-rereviewed")))
	approveTaskReview(t, f, "a", "merged-forward-a")
	if mergers := startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "a"); len(mergers) != 0 {
		t.Fatalf("before a's head was read, a's merger has the starts %+v: want none", mergers)
	}
	proveTaskHead(t, f.pool, f.engine, f.issue.Key, "a")
	if mergers := startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "a"); len(mergers) != 1 {
		t.Fatalf("once a's tester and reviewer passed it again at merged-forward-a and a's head was read, a's merger has the starts %+v: want one", mergers)
	}
}

// recordHandshake records that the agent of token, of role, took the run of entry: its claim works
// in the session ses-<role>, its handshake confirming that entry, as the supervisor writes it once a
// turn takes the start.
func recordHandshake(t *testing.T, f *attestationFixture, role claim.Role, token claim.Token, entry int64) {
	t.Helper()
	if _, err := f.pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, handshake_entry, handshake_generation, handshake_queued_at, handshake_confirmed_at)
		values ($1, 'legion', $2, $2, $3, 1, $4, '', 'working', 0, 0, 0, 0, $5, 1, $6, $6)
		on conflict (token) do update set handshake_entry = $5, handshake_generation = 1, handshake_queued_at = $6, handshake_confirmed_at = $6`,
		string(token), f.issue.Key, string(role), "ses-"+string(role), entry, stepClock); err != nil {
		t.Fatalf("record that the %s's agent took its run of entry %d: %v", role, entry, err)
	}
}

// A step running in its normal place holds no external return, even where its earlier pass is
// stale and the failure read the head it now reads. a's reviewer passes head-a, then a merge forward
// moves a's work to merged-forward-a. x joins that work beside a's tester's stale rerun, which fails
// and returns a. Its implementer passes again at that same head; its tester passes in place, and
// its reviewer starts in place with its earlier pass still reading head-a. x's failure then returns
// a at once, gives its report to the implementer and ends the reviewer's unreported run. After the
// rework passes at repaired-a, x leaves its gate to join that rework.
//
// Control: in holdsReturn, replace
// `if !input.RerunsStale || input.JoinedHead == "" || readHeadOf(attester, input.Task) != input.JoinedHead {`
// with `if input.JoinedHead == "" || readHeadOf(attester, input.Task) != input.JoinedHead {`.
// The first return assertion fails: "x's failure left a at step 3 with 1 returns: want its
// implementer at step 1 with two returns, one for each failure".
func TestAFailureAtTheHeadOfAStepRunningInItsPlaceReturnsTheTaskAtOnce(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer", "tester", "reviewer"}, agents: []claim.Agent{"implementer", "tester", "reviewer"},
			state: record.TaskRunning, place: stepPlace(2)},
		planTask{id: "x", steps: []string{"tester"}, agents: []claim.Agent{"tester-x"}, needs: []string{"a"}, state: record.TaskWaiting})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		return f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "a", "head-a")
	})
	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleTester)
	mustTake(t, "a's tester passing head-a", f.complete("a", claim.RoleTester, "tester", "pass", "a-tested"))
	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleReviewer)
	reviewPushing(t, f, "head-a")
	landMergeForward(t, f, "head-a", "merged-forward-a", phase.Reviewing)
	joinEnds(t, f.pool, f.engine, f.issue.Key, "x")
	deliverStart(t, f.pool, f.issue.Key, "x", claim.RoleTester)
	x := tasksOf(t, f.pool, f.engine, f.issue.Key)["x"]
	if readHeadOf(x, "a") != "merged-forward-a" {
		t.Fatalf("x joined a at %+v: want its work at merged-forward-a", x.JoinedInputs)
	}

	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleTester)
	apply := applyFactsRaw(t, f.pool, f.engine)
	mustTake(t, "a's tester failing its stale rerun",
		apply("a-retest-failed", attestsAt(f, claim.RoleTester, "tester", "fail", "merged-forward-a", "head-a", "a-retest-failed")))
	if a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]; a.Place != stepPlace(1) || a.Counts.Pass != 1 {
		t.Fatalf("a's stale tester failure left a %+v: want its implementer at step 1 with one return", a)
	}
	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleImplementer)
	implementsAt(t, f, "implementer", "merged-forward-a", "a-reimplemented")
	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleTester)
	mustTake(t, "a's tester passing the same head in its place",
		apply("a-retested", attestsAt(f, claim.RoleTester, "tester", "pass", "merged-forward-a", "merged-forward-a", "a-retested")))
	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleReviewer)
	a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]
	reviewed, _ := evidenceOf(f.evidence(), "a", "a", 3)
	if a.State != record.TaskRunning || a.Place != stepPlace(3) || a.StepWait != record.StepWaitNone || a.RerunsStale ||
		a.JoinedHead != "merged-forward-a" || reviewed.Verdict != "pass" || reviewed.ReadHead != "head-a" {
		t.Fatalf("before x's failure, a stands %+v with its reviewer's evidence %+v: want its reviewer running in place with a stale pass of head-a", a, reviewed)
	}
	reviewer := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", claim.RoleReviewer)
	recordHandshake(t, f, claim.RoleReviewer, reviewer.Claim, reviewer.Entry.Entry)
	const report = "x finds that a's merged-forward work violates its input contract"
	failed := completedBy(t, f.issue.Key, claim.RoleTester, "tester-x", "x", "fail")
	failed.Entry = taskRoleRun(t, f.pool, f.engine, f.issue.Key, "x", claim.RoleTester).Entry.Entry
	failed.HandoffRecord, failed.Summary = "x-failed-a", report
	mustTake(t, "x's failure while a's reviewer runs in place", apply("x-failed-a", failed))
	a = tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]
	if a.State != record.TaskRunning || a.Place != stepPlace(1) || a.Counts.Pass != 2 || a.RerunsStale {
		t.Fatalf("x's failure left a at step %d with %d returns: want its implementer at step 1 with two returns, one for each failure", a.Place.Position, a.Counts.Pass)
	}
	starts := startsOfTask(t, f.pool, f.issue.Key, claim.RoleImplementer, "a")
	if len(starts) != 1 || !strings.Contains(starts[0].Task, report) {
		t.Fatalf("x's failure queued implementation starts %+v: want one carrying x's report %q", starts, report)
	}
	var given bool
	seedRecord(t, f.pool, func(tx pgx.Tx) (err error) {
		given, err = f.engine.store.Processed(t.Context(), tx, reportGivenSource, reportGivenKey(f.issue, x, failed.Entry, "a"))
		return err
	})
	if x := tasksOf(t, f.pool, f.engine, f.issue.Key)["x"]; x.StepWait != record.StepWaitAttestation || !given {
		t.Fatalf("x stands %+v with its failure given %t: want it waiting for a's rework with its report already given", x, given)
	}
	var ended []record.CapPrompt
	for _, message := range attestationMessages(t, f.pool, f.issue.Key) {
		if message.Claim == reviewer.Claim && strings.Contains(message.Body, "RERUN_ENDED") {
			ended = append(ended, message)
		}
	}
	if len(ended) != 1 {
		t.Fatalf("a's reviewer received ended-run messages %+v: want one ending its run at x's return", ended)
	}

	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleImplementer)
	implementsAt(t, f, "implementer", "repaired-a", "a-repaired")
	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleTester)
	mustTake(t, "a's tester passing the repaired work",
		apply("a-repair-tested", attestsAt(f, claim.RoleTester, "tester", "pass", "repaired-a", "repaired-a", "a-repair-tested")))
	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleReviewer)
	mustTake(t, "a's reviewer completing the repaired work",
		apply("a-repair-reviewed", attestsAt(f, claim.RoleReviewer, "reviewer", "", "repaired-a", "repaired-a", "a-repair-reviewed")))
	approveTaskReview(t, f, "a", "repaired-a")
	if after := tasksOf(t, f.pool, f.engine, f.issue.Key)["x"]; after.StepWait != record.StepWaitJoin || after.JoinAttempt != x.JoinAttempt+1 {
		t.Fatalf("after a's repair passed, x stands %+v: want a new join instead of its failed report's gate", after)
	}
}

// zHeldReport is the summary of z's tester's failure of a at reviewed-a, which a's run again holds
// (heldRerunWalk).
const zHeldReport = "z's tester finds that a.txt does not hold what z reads at reviewed-a: a fails"

// heldRerunWalk is staleTesterWalk with z, `tester`, which needs a and attests it: a's tester
// passes a at head-a, a's reviewer's run pushes reviewed-a and passes a there, so a's tester runs
// again from head-a to reviewed-a, and its agent takes that run, the claim's handshake confirming
// the run's entry, as the supervisor writes it once a turn takes the start. z, started once a's last
// step passed, read a's work at reviewed-a (its joined work:a) and failed a there in the run of its
// step, its report on its tester's row, and waits at its gate with that failure given to nobody: the
// state returnAttested leaves where a run again holds a failure (holdsReturn), seeded as it stands.
func heldRerunWalk(t *testing.T) *attestationFixture {
	t.Helper()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer", "tester", "reviewer"}, agents: []claim.Agent{"implementer", "tester", "reviewer"},
			state: record.TaskRunning, place: stepPlace(2)},
		planTask{id: "z", steps: []string{"tester"}, agents: []claim.Agent{"tester-z"}, needs: []string{"a"}, state: record.TaskWaiting})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		return f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "a", "head-a")
	})
	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleTester)
	mustTake(t, "a's tester passing a at head-a", f.complete("a", claim.RoleTester, "tester", "pass", "a-tested"))
	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleReviewer)
	reviewPushing(t, f, "reviewed-a")
	assertTesterRunsAgain(t, f, "reviewed-a")
	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleTester)

	rerun := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", claim.RoleTester)
	recordHandshake(t, f, claim.RoleTester, agentClaim(t, f.issue.Key, "tester"), rerun.Entry.Entry)
	seedRunAt(t, f.pool, f.issue.Key, 1, record.StepPlace{Task: "z", Kind: record.PlaceStep, Place: 1}, agentClaim(t, f.issue.Key, "tester-z"),
		record.RunEntry{Entry: 9, Task: "Test task z."}, stepClock, false)
	z := tasksOf(t, f.pool, f.engine, f.issue.Key)["z"]
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		if err := records.MoveTask(ctx, tx, z.ID, stepPlace(1), record.TaskRunning); err != nil {
			return err
		}
		since := stepClock
		if err := records.SetStepWait(ctx, tx, f.issue.Key, 1, "z", record.StepWaitAttestation, &since); err != nil {
			return err
		}
		if err := records.SetJoinedHeads(ctx, tx, f.issue.Key, 1, "z", "head-z", map[string]string{"a": "head-a", "work:a": "reviewed-a"}); err != nil {
			return err
		}
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: f.issue.Key, Role: claim.RoleTester, StepTask: "z", StepPlace: 1,
			HandoffCommit: "head-z", HandoffRecord: "z-failed-a", LastHandoff: "z-failed-a", HandoffVersion: 1, Verdict: "fail", Summary: zHeldReport,
			CompletedAt: stepClock}); err != nil {
			return err
		}
		return records.PutAttestation(ctx, tx, record.Attestation{Issue: f.issue.Key, Generation: 1, Task: "a", Attester: "z", Position: 1, Entry: 9,
			Attempt: z.JoinAttempt, SourceHead: "head-a", ReadHead: "head-z", Verdict: "fail", Report: "z-failed-a"})
	})
	return f
}

// A merge forward that lands on the head a run again holds failures at moves that run to another
// head, so it holds them no longer (root R24): the task returns once, with every held report, before
// its joined head moves. a's tester runs again from head-a to reviewed-a, its agent at work, and z's
// failure of a at reviewed-a waits for that run (heldRerunWalk). The merge of main forward onto
// reviewed-a, asked of a's implementer in testing, lands at merged-forward-a through the engine's
// own landing (landMergeForward, which reads the pull request as a synchronize does): a returns to
// its implementer, step 1, one return counted, its mark ended and its joined head still reviewed-a;
// its implementer starts once, in its own session, told z's report; the return ends the tester's
// run again, its agent told that its step runs again in its place once the rework passes step 1;
// and no share of z's report reaches the implementer, the return having given it.
//
// The fault it catches, with its one-site control and the line the test fails at: the held return
// not made at the landing (moveJoinedHeadToLanded's `returned, err := e.returnHeldReports(ctx,
// tx, s, record.PhaseRow{})` reading `returned, err := false, error(nil)`): the head moves to
// merged-forward-a and the rerun reads up to it, z's failure given to nobody, and the test fails at
// "once the merge forward landed at merged-forward-a while a's tester's run again held z's failure,
// a stands ...: want it returned to its implementer's step 1 with one return, unmarked, its joined head still reviewed-a".
func TestAForwardMergeThatLandsWhileARerunHoldsAFailureReturnsTheTaskWithIt(t *testing.T) {
	t.Parallel()
	f := heldRerunWalk(t)
	landMergeForward(t, f, "reviewed-a", "merged-forward-a", phase.Testing)
	if a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]; a.State != record.TaskRunning || a.Place != stepPlace(1) || a.Counts.Pass != 1 ||
		a.RerunsStale || a.JoinedHead != "reviewed-a" {
		t.Fatalf("once the merge forward landed at merged-forward-a while a's tester's run again held z's failure, a stands %+v: want it returned to its implementer's step 1 with one return, unmarked, its joined head still reviewed-a",
			a)
	}
	starts := startsOfTask(t, f.pool, f.issue.Key, claim.RoleImplementer, "a")
	if len(starts) != 1 || starts[0].FreshSession || startClaim(t, f.issue.Key, starts[0]) != agentClaim(t, f.issue.Key, "implementer") ||
		!strings.Contains(starts[0].Task, zHeldReport) {
		t.Fatalf("once a returned at the landing, its implementer has the starts %+v: want one, in its own session, told z's report %q", starts, zHeldReport)
	}
	var ended, shared []record.CapPrompt
	for _, message := range attestationMessages(t, f.pool, f.issue.Key) {
		switch {
		case message.Claim == agentClaim(t, f.issue.Key, "tester") && strings.Contains(message.Body, "Legion ended your run of step 2 of task a"):
			ended = append(ended, message)
		case message.Claim == agentClaim(t, f.issue.Key, "implementer") && strings.Contains(message.Body, zHeldReport):
			shared = append(shared, message)
		}
	}
	if len(ended) != 1 || !strings.Contains(ended[0].Body, "in its place, at the head that holds the rework, once the rework passes step 1, the implementation step before it") {
		t.Fatalf("a's tester was told %+v at the return: want one message that its run again ended and that its step runs again in its place once the rework passes step 1", ended)
	}
	if len(shared) != 0 {
		t.Fatalf("a's implementer was told z's report apart from its start: %+v; want it carried by the return alone", shared)
	}
}

// landMergeForward lands the merge of main forward onto from on the pull request of f's task a,
// asked of a's implementer in phase at: the pull request moves to landed, and the merge forward is
// recorded as landed there (mergeForwardLanded) in a fact of its own, which the settle follows as it
// follows a synchronize. The pull request is read as the synchronize reads it
// (pullRequestSynchronized's pullRequest), with what it remembers of its settled heads,
// since the landing writes it back.
func landMergeForward(t *testing.T, f *attestationFixture, from, landed string, at phase.Phase) {
	t.Helper()
	pr := f.pulls["a"]
	pr.HeadSHA = landed
	pr.MergeForward = &record.MergeForward{Head: from, Base: "main", Phase: at, Why: record.ConflictRequiresCurrent, AskedAt: stepClock}
	seedPR(t, f.pool, pr)
	onTask(t, f.pool, f.engine, f.issue.Key, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		moved, err := f.engine.pullRequest(ctx, tx, pr.Repo, pr.Number)
		if err != nil {
			return err
		}
		if moved == nil {
			t.Fatalf("no pull request of task a is recorded on %s of %s", pr.Branch, pr.Repo)
		}
		return f.engine.mergeForwardLanded(ctx, tx, s, moved)
	})
}

// A forward merge that lands while a task waits at its last step's gate changes the work that each
// of its passes read, so each step runs again before the task merges (root R24): until a read of a
// merge's conflicts arrives, every later commit makes a pass stale, a forward merge among them, and
// no step would otherwise read what a merge that resolved a conflict changed. Task a, `implementer
// tester reviewer`: its tester passes a at head-a and its reviewer approves head-a, which passes a's
// last step, and a waits at its gate for the read of its head. The merge of main forward onto
// head-a, asked of the implementer in reviewing, lands at merged-forward-a: a's joined head moves
// there, and a's tester, the earliest step whose pass read head-a, runs again in its own session
// from head-a to merged-forward-a, with no return counted and no merger started. Its pass there runs
// the reviewer again, whose pass read head-a too, and a's merger starts only once both passed again
// at merged-forward-a and a's head was read.
//
// The fault it catches is a merge forward that reaches the merger unread by any step (its control:
// moveJoinedHeadToLanded without its lastPassed clause, under which a's joined head stays at head-a,
// no tester starts, and the check after the landing fails with "once the merge forward landed while
// a waited at its gate, a stands ...").
func TestAForwardMergeThatLandsWhileATaskWaitsAtItsGateRunsItsStepsAgain(t *testing.T) {
	t.Parallel()
	f := staleTesterWalk(t, "head-a")
	if a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]; a.State != record.TaskRunning || a.Place != stepPlace(3) ||
		a.StepWait != record.StepWaitAttestation || a.RerunsStale || a.JoinedHead != "head-a" {
		t.Fatalf("once a's reviewer approved head-a, a stands %+v: want it waiting at its last step's gate at head-a, no rerun marked", a)
	}
	if testers, mergers := startsOfTask(t, f.pool, f.issue.Key, claim.RoleTester, "a"), startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "a"); len(testers) != 0 || len(mergers) != 0 {
		t.Fatalf("while a waits at its gate, a's tester has the starts %+v and its merger %+v: want neither", testers, mergers)
	}

	landMergeForward(t, f, "head-a", "merged-forward-a", phase.Reviewing)
	a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]
	starts := startsOfTask(t, f.pool, f.issue.Key, claim.RoleTester, "a")
	if a.State != record.TaskRunning || a.Place != stepPlace(2) || a.StepWait != record.StepWaitNone || !a.RerunsStale || a.Counts.Pass != 0 ||
		a.JoinedHead != "merged-forward-a" || len(starts) != 1 || starts[0].FreshSession || startClaim(t, f.issue.Key, starts[0]) != agentClaim(t, f.issue.Key, "tester") ||
		!strings.Contains(starts[0].Task, "Step 2 of task a runs again") || !strings.Contains(starts[0].Task, "read what changed from head-a to merged-forward-a") {
		t.Fatalf("once the merge forward landed while a waited at its gate, a stands %+v with its tester's starts %+v: want its tester, whose pass read head-a, run again from head-a to merged-forward-a in its own session, marked, with no return counted",
			a, starts)
	}
	if mergers := startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "a"); len(mergers) != 0 {
		t.Fatalf("once the merge forward landed, before a's tester passed again, a's merger has the starts %+v: want none", mergers)
	}

	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleTester)
	apply := applyFactsRaw(t, f.pool, f.engine)
	mustTake(t, "a's tester passing a again at merged-forward-a",
		apply("a-retested", provedCompletion(f, claim.RoleTester, "tester", "pass", "merged-forward-a", "a-retested")))
	a = tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]
	starts = startsOfTask(t, f.pool, f.issue.Key, claim.RoleReviewer, "a")
	if a.State != record.TaskRunning || a.Place != stepPlace(3) || a.StepWait != record.StepWaitNone || !a.RerunsStale || len(starts) != 1 ||
		starts[0].FreshSession || startClaim(t, f.issue.Key, starts[0]) != agentClaim(t, f.issue.Key, "reviewer") ||
		!strings.Contains(starts[0].Task, "Step 3 of task a runs again") || !strings.Contains(starts[0].Task, "read what changed from head-a to merged-forward-a") {
		t.Fatalf("after a's tester passed a again at merged-forward-a, a stands %+v with its reviewer's starts %+v: want its reviewer, whose pass read head-a, run again from head-a to merged-forward-a in its own session, marked",
			a, starts)
	}
	if mergers := startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "a"); len(mergers) != 0 {
		t.Fatalf("while a's reviewer runs again, a's merger has the starts %+v: want none", mergers)
	}

	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleReviewer)
	mustTake(t, "a's reviewer completing again at merged-forward-a",
		apply("a-rereviewed", provedCompletion(f, claim.RoleReviewer, "reviewer", "", "merged-forward-a", "a-rereviewed")))
	approveTaskReview(t, f, "a", "merged-forward-a")
	if mergers := startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "a"); len(mergers) != 0 {
		t.Fatalf("before a's head was read, a's merger has the starts %+v: want none", mergers)
	}
	proveTaskHead(t, f.pool, f.engine, f.issue.Key, "a")
	if mergers := startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "a"); len(mergers) != 1 {
		t.Fatalf("once a's tester and reviewer passed it again at merged-forward-a and a's head was read, a's merger has the starts %+v: want one", mergers)
	}
}

// A step whose pass went stale runs again only where its role still exists (root R24, and the stop
// of a step whose role the deployment no longer defines): task a, `implementer checker reviewer`,
// on a deployment that defines the checker of the type testing; the checker passes a at head-a, and
// the deployment then stops defining the checker while a stands at its reviewer's step, whose run
// pushes reviewed-a and passes a there. The checker's pass is stale, and its step names a role that
// no longer exists: a stops where it stands, naming step 2's lost role, its owner is told, and no
// checker and no merger start.
//
// The fault it catches is a rerun that starts a role the deployment dropped (its control: rerunStale
// without its lostAt check, under which the checker starts again and the check fails with "once a's
// last step passed with the checker's pass of a stale and the checker no longer defined, a stands
// ...").
func TestAStaleStepWhoseRoleTheDeploymentDroppedStopsItsTaskAndStartsNoRole(t *testing.T) {
	t.Parallel()
	f := passedMiddle(t, "checker")
	// The boot's scan reads the step a stands at and the steps after it, so it stops nothing here.
	f.engine.cfg.Deployment = plan.Deployment{Roles: plan.BuiltinRoles()}
	reviewPushing(t, f, "reviewed-a")
	a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]
	checkers := startsOfTask(t, f.pool, f.issue.Key, claim.Role("checker"), "a")
	if a.State != record.TaskStopped || !strings.Contains(a.StoppedReason, "step 2 names the role checker, which the deployment no longer defines") ||
		a.RerunsStale || len(checkers) != 0 {
		t.Fatalf("once a's last step passed with the checker's pass of a stale and the checker no longer defined, a stands %+v with the checker's starts %+v: want a stopped naming step 2's lost role, no rerun marked and no checker started",
			a, checkers)
	}
	if told := noticesOf(t, f.pool, f.issue.Key, "task-stopped"); len(told) != 1 || !strings.Contains(told[0].Reason, "step 2 names the role checker") {
		t.Fatalf("the stop of a told its owner %+v: want one task-stopped notice naming step 2's lost role", told)
	}
	if mergers := startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "a"); len(mergers) != 0 {
		t.Fatalf("after a stopped, a's merger has the starts %+v: want none", mergers)
	}
}

// A step of a task that implements none, whose pass of its inputs a later step's commit made stale,
// runs again before the task passes its last step (root R24, R26): c, `tester reviewer`, needs a and
// b, and d needs c. c's tester passes a and b at head-c; c's reviewer's run pushes reviewed-c and
// passes c there, which makes reviewed-c the head c passed. The tester's passes read head-c, so c
// waits at its last step and its tester runs again in its own session, from head-c to reviewed-c,
// with no return counted, while d waits. Its pass at reviewed-c takes c back to its last step, whose
// pass stands, starts no reviewer, and passes c: d starts, waiting for the join of c's work.
//
// The fault it catches is a pass of an attesting task's step read before its later step's commit
// (its control: staleStepPass reading only a task's pass of its own work, under which c passes at
// once, d starts, and the first check fails with "once c's last step passed at reviewed-c, c stands
// ...").
func TestAStepOfATaskThatImplementsNoneRunsAgainWhenALaterStepsCommitMadeItsPassStale(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester", "reviewer"}, agents: []claim.Agent{"tester", "reviewer"}, needs: []string{"a", "b"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "d", steps: []string{"tester"}, agents: []claim.Agent{"tester-2"}, needs: []string{"c"}, state: record.TaskWaiting})
	apply := applyFactsRaw(t, f.pool, f.engine)
	deliverStart(t, f.pool, f.issue.Key, "c", claim.RoleTester)
	mustTake(t, "c's tester passing a and b at head-c", f.complete("c", claim.RoleTester, "tester", "pass", "c-tested"))
	deliverStart(t, f.pool, f.issue.Key, "c", claim.RoleReviewer)
	pr := f.pulls["c"]
	pr.HeadSHA = "reviewed-c"
	seedPR(t, f.pool, pr)
	reviewed := completedBy(t, f.issue.Key, claim.RoleReviewer, "reviewer", "c", "")
	reviewed.Commit, reviewed.HandoffRecord = "reviewed-c", "c-reviewed"
	reviewed.Entry = taskRoleRun(t, f.pool, f.engine, f.issue.Key, "c", claim.RoleReviewer).Entry.Entry
	reviewed.AttestationRead = &intake.AttestationRead{Task: "c", Position: 2, Entry: reviewed.Entry, Attempt: tasksOf(t, f.pool, f.engine, f.issue.Key)["c"].JoinAttempt,
		Head: "reviewed-c", Inputs: map[string]string{"a": "head-a", "b": "head-b"}}
	mustTake(t, "c's reviewer completing at the head it pushed", apply("c-reviewed", reviewed))
	approveTaskReview(t, f, "c", "reviewed-c")

	c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
	starts := startsOfTask(t, f.pool, f.issue.Key, claim.RoleTester, "c")
	if c.State != record.TaskRunning || c.Place != stepPlace(1) || !c.RerunsStale || c.Counts.Pass != 0 || c.PassedHead != "reviewed-c" ||
		len(starts) != 1 || starts[0].FreshSession || startClaim(t, f.issue.Key, starts[0]) != agentClaim(t, f.issue.Key, "tester") ||
		!strings.Contains(starts[0].Task, "Step 1 of task c runs again") || !strings.Contains(starts[0].Task, "read what changed from head-c to reviewed-c") {
		t.Fatalf("once c's last step passed at reviewed-c, c stands %+v with its tester's starts %+v: want its tester, whose passes of a and b read head-c, run again from head-c to reviewed-c in its own session, marked, with no return counted",
			c, starts)
	}
	if d := tasksOf(t, f.pool, f.engine, f.issue.Key)["d"]; d.State != record.TaskWaiting {
		t.Fatalf("while c's tester runs again, d stands %+v: want it waiting, not started on c's work", d)
	}

	deliverStart(t, f.pool, f.issue.Key, "c", claim.RoleTester)
	retested := completedBy(t, f.issue.Key, claim.RoleTester, "tester", "c", "pass")
	retested.Commit, retested.HandoffRecord = "reviewed-c", "c-retested"
	retested.Entry = taskRoleRun(t, f.pool, f.engine, f.issue.Key, "c", claim.RoleTester).Entry.Entry
	mustTake(t, "c's tester passing a and b again at reviewed-c", apply("c-retested", retested))
	tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
	if c := tasks["c"]; c.State != record.TaskPassed || c.RerunsStale {
		t.Fatalf("after c's tester passed again at reviewed-c, c stands %+v: want it passed, no rerun marked", c)
	}
	if d := tasks["d"]; d.State != record.TaskRunning || d.StepWait != record.StepWaitJoin {
		t.Fatalf("once c passed again, d stands %+v: want it started, waiting for the join of c's work", d)
	}
	for _, id := range []string{"a", "b"} {
		if tested, _ := evidenceOf(f.evidence(), id, "c", 1); tested.Verdict != "pass" || tested.ReadHead != "reviewed-c" {
			t.Fatalf("after c's tester ran again, its evidence of %s is %+v: want its pass at reviewed-c", id, tested)
		}
	}
	if reviewers := startsOfTask(t, f.pool, f.issue.Key, claim.RoleReviewer, "c"); len(reviewers) != 0 {
		t.Fatalf("after c's tester ran again, c's reviewer has the starts %+v: want none, its pass stands", reviewers)
	}
}

// betweenImplementations is LEGION-208's one task a, `implementer <middle> implementer` of the agents
// implementer, middle and implementer-2, on a run that selects task attestation, standing at its
// first step, whose start is queued: middle, the tester or the reviewer, stands between two
// implementation steps of its own task. register_plan refuses such a plan on this release (plan's
// roleTwice: a task names the role implementer at two steps), so no whole-daemon test can give it,
// and these tests walk it through the engine's facts.
func betweenImplementations(t *testing.T, middle string) *attestationFixture {
	t.Helper()
	return newAttestationFixture(t, planTask{id: "a", steps: []string{"implementer", middle, "implementer"},
		agents: []claim.Agent{"implementer", claim.Agent(middle), "implementer-2"}, state: record.TaskRunning, place: stepPlace(1)})
}

// implementsAt is the pass of the implementation step task a of f stands at, by agent, at head: the
// implementer's push moves a's pull request to head, and its completion names head and report. It
// fails unless the completion is taken.
func implementsAt(t *testing.T, f *attestationFixture, agent claim.Agent, head, report string) {
	t.Helper()
	pr := f.pulls["a"]
	pr.HeadSHA = head
	seedPR(t, f.pool, pr)
	fact := completedBy(t, f.issue.Key, claim.RoleImplementer, agent, "a", "")
	fact.Commit, fact.HandoffRecord = head, report
	fact.Entry = taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", claim.RoleImplementer).Entry.Entry
	mustTake(t, "a's "+string(agent)+" passing "+head, applyFactsRaw(t, f.pool, f.engine)(report, fact))
}

// attestsAt is provedCompletion with the ancestry read the route makes of a step of task a that
// reads a at source: the completion names head, which holds source.
func attestsAt(f *attestationFixture, role claim.Role, agent claim.Agent, verdict, head, source, report string) intake.HandoffComplete {
	f.t.Helper()
	fact := provedCompletion(f, role, agent, verdict, head, report)
	fact.AttestationRead.Inputs = map[string]string{"a": source}
	return fact
}

// A tester between two implementation steps of its own task reads the head of the one before it,
// its pass goes stale at the commit of the later one, and it runs again at the head the task's last
// step passed at (root R24). Task a, `implementer tester implementer`: its first implementer passes
// at h1-a, which records no implementation pass; its tester passes a at h1-a, its evidence naming
// h1-a as the head it read a at; its second implementer passes at h2-a, a's last step, which records
// h2-a. a does not merge: its tester runs again, in its own session, told it runs again from h1-a to
// h2-a and that it pushes no commit, with no return counted. Its pass at h2-a names h2-a, takes a
// back to its last step, whose pass stands, and a's merger starts once a's head is read.
//
// The faults it catches, each with its one-site control and the line the test fails at:
//   - the tester refused for want of a passed head (record's CompletionInputs with its `if id ==
//     task {` reading `if false {`): "a's tester passing a at h1-a, the head a's first implementer
//     pushed = ... ATTESTATION_INPUT_RUNNING ..., want it taken";
//   - its pass not stale once the later implementation step committed (staleStepPass's
//     `(a.SourceHead == input.PassedHead || readsEarlierHead(stored, task.Task, id, step.Position))`
//     reading `a.SourceHead == input.PassedHead`): "once a's second implementer passed at h2-a, a
//     stands ...: want it running at its tester's step 2 again ...";
//   - its run again reading the earlier head (record's OwnReadOf without its `if rerun {` block):
//     "a's tester passing a again at h2-a, the head a's last step passed at = ...
//     ATTESTATION_STALE_READ ..., want it taken".
func TestATesterBetweenTwoImplementationStepsReadsTheEarlierHeadAndRunsAgainAtThePassedHead(t *testing.T) {
	t.Parallel()
	f := betweenImplementations(t, "tester")
	apply := applyFactsRaw(t, f.pool, f.engine)
	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleImplementer)
	implementsAt(t, f, "implementer", "h1-a", "a-implemented")
	if a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]; a.Place != stepPlace(2) || a.PassedHead != "" {
		t.Fatalf("a's first implementer's pass of h1-a left a %+v: want it at its tester's step 2 with no implementation pass recorded", a)
	}

	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleTester)
	mustTake(t, "a's tester passing a at h1-a, the head a's first implementer pushed",
		apply("a-tested", attestsAt(f, claim.RoleTester, "tester", "pass", "h1-a", "h1-a", "a-tested")))
	if tested, _ := evidenceOf(f.evidence(), "a", "a", 2); tested.Verdict != "pass" || tested.SourceHead != "h1-a" || tested.ReadHead != "h1-a" {
		t.Fatalf("a's tester's evidence is %+v: want its pass of a at h1-a, read at h1-a", tested)
	}
	if a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]; a.Place != stepPlace(3) || a.RerunsStale {
		t.Fatalf("a's tester's pass left a %+v: want it at its second implementer's step 3", a)
	}

	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleImplementer)
	implementsAt(t, f, "implementer-2", "h2-a", "a-implemented-again")
	a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]
	if a.State != record.TaskRunning || a.Place != stepPlace(2) || a.StepWait != record.StepWaitNone || !a.RerunsStale ||
		a.Counts.Pass != 0 || a.PassedHead != "h2-a" || a.JoinedHead != "h2-a" {
		t.Fatalf("once a's second implementer passed at h2-a, a stands %+v: want it running at its tester's step 2 again, marked as a stale rerun, with no return counted and its passed and joined heads h2-a", a)
	}
	starts := startsOfTask(t, f.pool, f.issue.Key, claim.RoleTester, "a")
	if len(starts) != 1 || starts[0].FreshSession || startClaim(t, f.issue.Key, starts[0]) != agentClaim(t, f.issue.Key, "tester") {
		t.Fatalf("once a's last step passed at h2-a, a's tester has the starts %+v: want one, in the session of the tester that passed a at h1-a", starts)
	}
	for _, want := range []string{"Step 2 of task a runs again", "read what changed from h1-a to h2-a", "pushes no commit"} {
		if !strings.Contains(starts[0].Task, want) {
			t.Fatalf("the start of a's tester again is told %q: want it to carry %q", starts[0].Task, want)
		}
	}
	if mergers := startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "a"); len(mergers) != 0 {
		t.Fatalf("while a's tester runs again, a's merger has the starts %+v: want none", mergers)
	}

	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleTester)
	mustTake(t, "a's tester passing a again at h2-a, the head a's last step passed at",
		apply("a-retested", attestsAt(f, claim.RoleTester, "tester", "pass", "h2-a", "h2-a", "a-retested")))
	a = tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]
	if a.State != record.TaskRunning || a.Place != stepPlace(3) || a.StepWait != record.StepWaitAttestation || a.RerunsStale || a.Counts.Pass != 0 {
		t.Fatalf("after the tester passed a again, a stands %+v: want it waiting at its last step's gate, no rerun marked, no return counted", a)
	}
	if tested, _ := evidenceOf(f.evidence(), "a", "a", 2); tested.Verdict != "pass" || tested.SourceHead != "h2-a" || tested.ReadHead != "h2-a" {
		t.Fatalf("after the tester passed a again, its evidence is %+v: want its pass of a at h2-a, read at h2-a", tested)
	}
	if implementers := startsOfTask(t, f.pool, f.issue.Key, claim.RoleImplementer, "a"); len(implementers) != 0 {
		t.Fatalf("after the tester passed a again, a's implementers have the starts %+v: want none, the last step's pass stands", implementers)
	}
	proveTaskHead(t, f.pool, f.engine, f.issue.Key, "a")
	if mergers := startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "a"); len(mergers) != 1 {
		t.Fatalf("once a's tester passed it again at h2-a and a's head was read, a's merger has the starts %+v: want one", mergers)
	}
}

// A failure of a tester between two implementation steps of its own task returns the task to the
// implementation step before it, and the tester then reads the head of that step's rework (root
// R24, R7). Task a, `implementer tester implementer`: its first implementer passes at h1-a, and its
// tester fails a there, its evidence naming h1-a. a returns to its first implementer, step 1, with
// one return counted, and that implementer starts in its own session; no step of a's second
// implementer starts. It passes its rework at h1b-a, and the tester, run in its place, passes a at
// h1b-a, its evidence naming h1b-a, which takes a to its second implementer with no implementation
// pass recorded.
//
// The faults it catches, each with its one-site control and the line the test fails at:
//   - the failure refused for want of a passed head (record's CompletionInputs with its `if id ==
//     task {` reading `if false {`): "a's tester failing a at h1-a = ... ATTESTATION_INPUT_RUNNING
//     ..., want it taken";
//   - the failure returning to no implementation step before the tester (line.go's returnTarget with
//     `if w.Steps[i].Type == plan.TypeImplementation {` reading `if false {`), under which a stops:
//     "a's tester's failure at h1-a left a ...: want it back at its first implementer's step 1 ...".
func TestATestersFailureBetweenTwoImplementationStepsReturnsItsTaskToTheEarlierOne(t *testing.T) {
	t.Parallel()
	f := betweenImplementations(t, "tester")
	apply := applyFactsRaw(t, f.pool, f.engine)
	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleImplementer)
	implementsAt(t, f, "implementer", "h1-a", "a-implemented")
	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleTester)
	mustTake(t, "a's tester failing a at h1-a", apply("a-test-failed", attestsAt(f, claim.RoleTester, "tester", "fail", "h1-a", "h1-a", "a-test-failed")))
	a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]
	starts := startsOfTask(t, f.pool, f.issue.Key, claim.RoleImplementer, "a")
	if a.State != record.TaskRunning || a.Place != stepPlace(1) || a.Counts.Pass != 1 || len(starts) != 1 ||
		starts[0].FreshSession || startClaim(t, f.issue.Key, starts[0]) != agentClaim(t, f.issue.Key, "implementer") {
		t.Fatalf("a's tester's failure at h1-a left a %+v with its implementers' starts %+v: want it back at its first implementer's step 1 with one return counted, and one start of that implementer in its own session",
			a, starts)
	}
	if failed, _ := evidenceOf(f.evidence(), "a", "a", 2); failed.Verdict != "fail" || failed.SourceHead != "h1-a" || failed.ReadHead != "h1-a" {
		t.Fatalf("a's tester's evidence is %+v: want its failure of a at h1-a, read at h1-a", failed)
	}

	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleImplementer)
	implementsAt(t, f, "implementer", "h1b-a", "a-reworked")
	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleTester)
	mustTake(t, "a's tester passing a at h1b-a, the head of a's rework",
		apply("a-tested", attestsAt(f, claim.RoleTester, "tester", "pass", "h1b-a", "h1b-a", "a-tested")))
	if tested, _ := evidenceOf(f.evidence(), "a", "a", 2); tested.Verdict != "pass" || tested.SourceHead != "h1b-a" || tested.ReadHead != "h1b-a" {
		t.Fatalf("after a's rework, its tester's evidence is %+v: want its pass of a at h1b-a, read at h1b-a", tested)
	}
	if a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]; a.Place != stepPlace(3) || a.PassedHead != "" || a.Counts.Pass != 1 {
		t.Fatalf("after the tester passed a's rework, a stands %+v: want it at its second implementer's step 3, no implementation pass recorded, one return counted", a)
	}
}

// A pass between two implementation steps of a task stands where the later one pushed nothing
// above the head it read (root R24: a pass goes stale on a later commit of the task's work, and a
// task is done once each step that attests it has a current pass at its head). Task a,
// `implementer tester implementer`: its first implementer passes at h1-a; its tester pushes t1-a
// and passes a there, its evidence naming h1-a, the head it read a at; its second implementer
// pushes nothing and passes at t1-a, which records t1-a. The tester's pass read t1-a, the head a's
// last step passed at, so it is not stale: the tester does not run again, a waits at its gate, and
// a's merger starts once a's head is read. On the tasks rig an implementer always commits, so the
// rig could not reach this case even with a plan register_plan takes.
//
// The fault it catches, with its one-site control and the line the test fails at: a pass between
// two implementation steps read only against the task's PassedHead (attesterCovered's
// `a.SourceHead != input.PassedHead && !readsEarlierHead(stored, task, id, step.Position) ||`
// reading `a.SourceHead != input.PassedHead ||`), under which the pass neither covers a nor goes
// stale: "once a's head was read, a's merger has the starts []: want one ...".
func TestAPassBetweenTwoImplementationStepsStandsWhereTheLaterStepPushedNothing(t *testing.T) {
	t.Parallel()
	f := betweenImplementations(t, "tester")
	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleImplementer)
	implementsAt(t, f, "implementer", "h1-a", "a-implemented")
	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleTester)
	mustTake(t, "a's tester passing a at t1-a, a commit of its own above h1-a",
		applyFactsRaw(t, f.pool, f.engine)("a-tested", attestsAt(f, claim.RoleTester, "tester", "pass", "t1-a", "h1-a", "a-tested")))
	if tested, _ := evidenceOf(f.evidence(), "a", "a", 2); tested.Verdict != "pass" || tested.SourceHead != "h1-a" || tested.ReadHead != "t1-a" {
		t.Fatalf("a's tester's evidence is %+v: want its pass of a at h1-a, read at t1-a", tested)
	}
	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleImplementer)
	implementsAt(t, f, "implementer-2", "t1-a", "a-implemented-again")
	a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]
	if a.State != record.TaskRunning || a.Place != stepPlace(3) || a.StepWait != record.StepWaitAttestation || a.RerunsStale || a.PassedHead != "t1-a" {
		t.Fatalf("once a's second implementer passed at t1-a, a stands %+v: want it waiting at its last step's gate with t1-a passed, no rerun marked", a)
	}
	if testers := startsOfTask(t, f.pool, f.issue.Key, claim.RoleTester, "a"); len(testers) != 0 {
		t.Fatalf("once a's second implementer passed at t1-a, a's tester has the starts %+v: want none, its pass of t1-a stands", testers)
	}
	proveTaskHead(t, f.pool, f.engine, f.issue.Key, "a")
	if mergers := startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "a"); len(mergers) != 1 {
		t.Fatalf("once a's head was read, a's merger has the starts %+v: want one, a's tester's pass of t1-a covering a", mergers)
	}
}

// A review between two implementation steps of its own task approves the head of the one before it
// (root R24). Task a, `implementer reviewer implementer`: its first implementer passes at h1-a,
// which records no implementation pass; its reviewer completes its read of h1-a, and its own
// approval of h1-a passes its step: the approval's evidence names h1-a as the head it read a at,
// and a moves to its second implementer's step.
//
// The fault it catches, with its one-site control and the line the test fails at: an approval read
// against the task's PassedHead alone (sourceHead without its `if read, earlier :=
// s.plan.OwnReadOf(task.Task, task.Place.Position, task.RerunsStale); read == record.OwnReadEarlier {`
// block), under which the approval of a task with no implementation pass recorded is never taken:
// "task a's reviewer's approval of h1-a moved nothing, want it to pass the review step".
func TestAReviewBetweenTwoImplementationStepsApprovesTheEarlierHead(t *testing.T) {
	t.Parallel()
	f := betweenImplementations(t, "reviewer")
	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleImplementer)
	implementsAt(t, f, "implementer", "h1-a", "a-implemented")
	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleReviewer)
	mustTake(t, "a's reviewer completing its read of h1-a",
		applyFactsRaw(t, f.pool, f.engine)("a-reviewed", attestsAt(f, claim.RoleReviewer, "reviewer", "", "h1-a", "h1-a", "a-reviewed")))
	approveTaskReview(t, f, "a", "h1-a")
	if approved, _ := evidenceOf(f.evidence(), "a", "a", 2); approved.Verdict != "pass" || approved.SourceHead != "h1-a" || approved.ReadHead != "h1-a" {
		t.Fatalf("a's reviewer's evidence is %+v: want its approval of a at h1-a, read at h1-a", approved)
	}
	if a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]; a.Place != stepPlace(3) || a.PassedHead != "" {
		t.Fatalf("a's reviewer's approval left a %+v: want it at its second implementer's step 3 with no implementation pass recorded", a)
	}
}

// beforeImplementation uses deployment roles that can precede the implementer:
// builtin tester/reviewer roles there are refused because they need its pull request.
// The prepared head is seeded as taskJoined records it; no implementation has passed.
func beforeImplementation(t *testing.T, after ...planTask) *attestationFixture {
	t.Helper()
	tasks := append([]planTask{{id: "a", steps: []string{"critic", "linter", "implementer"},
		agents: []claim.Agent{"critic", "linter", "implementer"}, state: record.TaskRunning, place: stepPlace(1)}}, after...)
	f := newAttestationFixture(t, tasks...)
	withDeployment(f.engine)
	if _, err := f.pool.Exec(t.Context(), `update plan_steps set type = case role when 'critic' then 'review' else 'testing' end
		where issue = $1 and task = 'a' and role in ('critic', 'linter')`, f.issue.Key); err != nil {
		t.Fatalf("record deployment attesters' types: %v", err)
	}
	return f
}

// zJoinedImplementedWork is beforeImplementation's a with z, `tester`, which needs a and attests it,
// walked to z's step: a's critic fails a at its prepared head, its linter passes, and its implementer
// passes at implemented-a, so a stands at its critic's step again, marked to run it again, with that
// start queued and taken by no agent; z joins a's work at implemented-a, and its tester takes its
// start. It returns the apply its facts went through.
func zJoinedImplementedWork(t *testing.T) (*attestationFixture, func(id string, fact intake.Fact) intake.Result) {
	t.Helper()
	f := beforeImplementation(t, planTask{id: "z", steps: []string{"tester"}, agents: []claim.Agent{"tester"},
		needs: []string{"a"}, state: record.TaskWaiting})
	deliverStart(t, f.pool, f.issue.Key, "a", "critic")
	mustTake(t, "the critic's initial failure", f.complete("a", "critic", "critic", "fail", "initial-failure"))
	deliverStart(t, f.pool, f.issue.Key, "a", "linter")
	mustTake(t, "the linter passing before implementation", f.complete("a", "linter", "linter", "pass", "linter-pass"))
	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleImplementer)
	implementsAt(t, f, "implementer", "implemented-a", "implemented")
	z := tasksOf(t, f.pool, f.engine, f.issue.Key)["z"]
	apply := applyFactsRaw(t, f.pool, f.engine)
	mustTake(t, "z's join of a's passed work", apply("joined-z", intake.TaskJoined{Issue: f.issue.Key, Generation: 1, Task: "z",
		Branch: z.BranchOf(f.issue.Key), Needs: z.Needs, Attempt: z.JoinAttempt, Head: "head-z",
		Inputs: map[string]string{"a": "implemented-a"}, SourceHeads: map[string]string{"a": "implemented-a"}}))
	deliverStart(t, f.pool, f.issue.Key, "z", claim.RoleTester)
	return f, apply
}

// The report cannot supply its own trusted source head before implementation.
// Control: let completionAttestations accept any fact.Commit in its ancestry check;
// the wrong-head report is taken instead of refused ATTESTATION_OLD_HEAD.
func TestAnOwnAttesterBeforeImplementationRefusesAnUnprovedHead(t *testing.T) {
	t.Parallel()
	f := beforeImplementation(t)
	deliverStart(t, f.pool, f.issue.Key, "a", "critic")
	fact := completedBy(t, f.issue.Key, "critic", "critic", "a", "fail")
	fact.Entry = taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", "critic").Entry.Entry
	fact.Commit, fact.HandoffRecord = "unrelated-head", "wrong-head"
	result := applyFactsRaw(t, f.pool, f.engine)("wrong-head", fact)
	if result.Refusal == nil || result.Refusal.Code != "ATTESTATION_OLD_HEAD" || !result.Unspent {
		t.Fatalf("the initial report at an unproved head = %+v (refusal %+v): want ATTESTATION_OLD_HEAD, unspent", result, result.Refusal)
	}
	if a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]; a.Place != stepPlace(1) || a.PassedHead != "" || len(f.evidence()) != 0 {
		t.Fatalf("the wrong-head report changed a or recorded evidence: %+v, %+v", a, f.evidence())
	}
	mustTake(t, "the critic failing a at its prepared head", f.complete("a", "critic", "critic", "fail", "initial-failure"))
	if a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]; a.State != record.TaskRunning || a.Place != stepPlace(2) || a.Counts.Pass != 0 {
		t.Fatalf("the valid initial failure left a %+v: want it on to step 2, with no return counted", a)
	}
}

// R24's own attesters before the first implementation step go on with failure
// reports and keep no pass. After the last step passes, they use the existing
// ordered rerun walk, in their own sessions. A failure in that walk counts once.
//
// One-site controls:
//   - transition's call to continueUnreturned replaced by stopUnreturned: "the critic's first failure left a ...";
//   - staleStepPass's own-failure branch removed: "after the last step passed at implemented-a ...";
//   - continueUnreturned's call to countPass replaced by an unchanged ReturnCounts read:
//     "the critic's failure in its run again left a ...";
//   - continueUnreturned's no-target nameMoveEnd omitted: "the critic's first end ...".
func TestOwnAttestersBeforeImplementationGoOnWithFailuresAndRunAgainInOrder(t *testing.T) {
	t.Parallel()
	f := beforeImplementation(t)
	deliverStart(t, f.pool, f.issue.Key, "a", "critic")
	mustTake(t, "the critic's first failure", f.complete("a", "critic", "critic", "fail", "critic-failed"))
	a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]
	starts := startsOfTask(t, f.pool, f.issue.Key, "linter", "a")
	if a.State != record.TaskRunning || a.Place != stepPlace(2) || a.Counts.Pass != 0 || len(starts) != 1 ||
		!strings.Contains(starts[0].Task, "Step 1 (critic) reported: fail") {
		t.Fatalf("the critic's first failure left a %+v and its linter's starts %+v: want step 2 with the failed report and no return", a, starts)
	}
	if end := lastEndOfStep(t, f.pool, f.issue.Key, "a", 1); resultOf(end) != "failed" || end.ReturnedTo != nil {
		t.Fatalf("the critic's first end = %+v: want failed, returned nowhere", end)
	}
	if evidence, _ := evidenceOf(f.evidence(), "a", "a", 1); evidence.Verdict != "fail" || evidence.SourceHead != "head-a" {
		t.Fatalf("the critic's first evidence = %+v: want failure at the prepared head, no pass", evidence)
	}
	if notices := noticesOf(t, f.pool, f.issue.Key, "task-stopped"); len(notices) != 0 {
		t.Fatalf("the initial own failure stopped a: %+v", notices)
	}

	deliverStart(t, f.pool, f.issue.Key, "a", "linter")
	mustTake(t, "the linter's first failure", f.complete("a", "linter", "linter", "fail", "linter-failed"))
	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleImplementer)
	implementsAt(t, f, "implementer", "implemented-a", "implemented")
	a = tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]
	starts = startsOfTask(t, f.pool, f.issue.Key, "critic", "a")
	if a.Place != stepPlace(1) || !a.RerunsStale || a.Counts.Pass != 0 || len(starts) != 1 ||
		starts[0].FreshSession || startClaim(t, f.issue.Key, starts[0]) != agentClaim(t, f.issue.Key, "critic") ||
		!strings.Contains(starts[0].Task, "earlier failure returned nothing") || !strings.Contains(starts[0].Task, "implemented-a") {
		t.Fatalf("after the last step passed at implemented-a, a stands %+v with critic's starts %+v: want its first failed step again in its own session, with no return counted", a, starts)
	}
	deliverStart(t, f.pool, f.issue.Key, "a", "critic")
	f.heads["a"] = "implemented-a"
	mustTake(t, "the critic's failure in its run again", f.complete("a", "critic", "critic", "fail", "critic-failed-again"))
	a = tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]
	starts = startsOfTask(t, f.pool, f.issue.Key, "linter", "a")
	if a.Place != stepPlace(2) || a.RerunsStale || a.Counts.Pass != 1 || len(starts) != 1 ||
		!strings.Contains(starts[0].Task, "Step 1 (critic) reported: fail") {
		t.Fatalf("the critic's failure in its run again left a %+v with linter's starts %+v: want step 2 with its failed report and one return counted", a, starts)
	}
	deliverStart(t, f.pool, f.issue.Key, "a", "linter")
	mustTake(t, "the linter passing in its place", f.complete("a", "linter", "linter", "pass", "linter-passed"))
	deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleImplementer)
	implementsAt(t, f, "implementer", "reworked-a", "reworked")
	f.heads["a"] = "reworked-a"
	deliverStart(t, f.pool, f.issue.Key, "a", "critic")
	mustTake(t, "the critic passing in its run again", f.complete("a", "critic", "critic", "pass", "critic-passed"))
	a = tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]
	if a.Place != stepPlace(2) || !a.RerunsStale || a.Counts.Pass != 1 {
		t.Fatalf("after critic passed, a stands %+v: want linter's stale pass read next, one return counted", a)
	}
	deliverStart(t, f.pool, f.issue.Key, "a", "linter")
	mustTake(t, "the linter passing in its run again", f.complete("a", "linter", "linter", "pass", "linter-passed-again"))
	proveTaskHead(t, f.pool, f.engine, f.issue.Key, "a")
	if starts := startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "a"); len(starts) != 1 {
		t.Fatalf("after every own attester passed at reworked-a, merger starts = %+v: want one", starts)
	}
	for _, position := range []int{1, 2} {
		if evidence, _ := evidenceOf(f.evidence(), "a", "a", position); evidence.Verdict != "pass" || evidence.ReadHead != "reworked-a" {
			t.Errorf("step %d's evidence = %+v: want its pass at reworked-a", position, evidence)
		}
	}
}

// An own no-target failure does not cancel an external failure held at that
// head: the external report's implementation target wins. Both reports go in
// one return, counted once, and the own run ends failed rather than fenced.
// Control: skip continueUnreturned's returnHeldReports call; the task goes to step 2
// instead and fails "the combined failure left a ...".
func TestAnOwnNoTargetRerunFailureSharesTheHeldExternalReturn(t *testing.T) {
	t.Parallel()
	f, apply := zJoinedImplementedWork(t)
	deliverStart(t, f.pool, f.issue.Key, "a", "critic")
	rerun := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", "critic")
	recordHandshake(t, f, "critic", agentClaim(t, f.issue.Key, "critic"), rerun.Entry.Entry)
	const externalReport = "z fails a at implemented-a while its critic reads it"
	external := completedBy(t, f.issue.Key, claim.RoleTester, "tester", "z", "fail")
	external.Entry = taskRoleRun(t, f.pool, f.engine, f.issue.Key, "z", claim.RoleTester).Entry.Entry
	external.HandoffRecord, external.Summary = "external-failure", externalReport
	mustTake(t, "z's held failure", apply("external-failure", external))
	if a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]; a.Place != stepPlace(1) || !a.RerunsStale || a.Counts.Pass != 0 {
		t.Fatalf("z's failure did not wait for the critic's report: %+v", a)
	}
	if z := tasksOf(t, f.pool, f.engine, f.issue.Key)["z"]; z.StepWait != record.StepWaitAttestation {
		t.Fatalf("z left its held failure gate before the critic reported: %+v", z)
	}
	const ownReport = "the critic also fails a at implemented-a"
	own := completedBy(t, f.issue.Key, "critic", "critic", "a", "fail")
	own.Entry, own.Commit, own.HandoffRecord, own.Summary = rerun.Entry.Entry, "implemented-a", "own-failure", ownReport
	mustTake(t, "the own failure sharing the external return", apply("own-failure", own))
	a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]
	starts := startsOfTask(t, f.pool, f.issue.Key, claim.RoleImplementer, "a")
	if a.Place != stepPlace(3) || a.Counts.Pass != 1 || a.RerunsStale || len(starts) != 1 ||
		!strings.Contains(starts[0].Task, externalReport) || !strings.Contains(starts[0].Task, ownReport) {
		t.Fatalf("the combined failure left a %+v with implementation starts %+v: want step 3, one return, both reports", a, starts)
	}
	if starts := startsOfTask(t, f.pool, f.issue.Key, "linter", "a"); len(starts) != 0 {
		t.Fatalf("the combined return also started the linter: %+v", starts)
	}
	if end := lastEndOfStep(t, f.pool, f.issue.Key, "a", 1); resultOf(end) != "failed" || end.ReturnedTo != nil || end.Report == nil || *end.Report != "own-failure" {
		t.Fatalf("the own reported run ended %+v: want failed with its report own-failure, returned nowhere, not stopped", end)
	}
}

// Even a non-attesting first step must prepare the head when a later attester
// precedes implementation. Legacy walks and ordinary pre-implementation roles
// retain their existing branch behavior. Control: only inspect Steps[0].
func TestBranchPreparationReadsAHeadBeforeAnyPreImplementationAttester(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		steps []record.PlanStep
		want  bool
	}{
		{[]record.PlanStep{{Type: plan.TypeReview, Role: "critic"}, {Type: plan.TypeImplementation, Role: "implementer"}}, true},
		{[]record.PlanStep{{Role: "planner"}, {Type: plan.TypeTesting, Role: "linter"}, {Type: plan.TypeImplementation, Role: "implementer"}}, true},
		{[]record.PlanStep{{Type: plan.TypeImplementation, Role: "implementer"}, {Type: plan.TypeTesting, Role: "tester"}}, false},
		{[]record.PlanStep{{Role: "audit"}, {Type: plan.TypeImplementation, Role: "implementer"}}, false},
		{[]record.PlanStep{{Type: plan.TypeReview, Role: "critic"}}, false},
	} {
		w := Walk{Branch: claim.IssueBranch("LEGION-208"), Steps: tc.steps, TaskAttestations: true}
		if got := joinsNeeds(w, "LEGION-208"); got != tc.want {
			t.Errorf("branch preparation for %+v = %t: want %t", tc.steps, got, tc.want)
		}
		w.TaskAttestations = false
		if joinsNeeds(w, "LEGION-208") {
			t.Errorf("a legacy walk with no needs queued a new branch read: %+v", w)
		}
	}
}

// R24's exception does not turn an ordinary step's no-target failure into a
// continuation, even on a run that selects task attestation.
// Control: remove transition's BeforeImplementation condition before continueUnreturned.
func TestAnOrdinaryFailureBeforeImplementationStillStopsItsTask(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t, planTask{id: "a", steps: []string{"audit", "implementer"},
		agents: []claim.Agent{"audit", "implementer"}, state: record.TaskRunning, place: stepPlace(1)})
	withDeployment(f.engine)
	if _, err := f.pool.Exec(t.Context(), `update plan_steps set type = 'security' where issue = $1 and task = 'a' and role = 'audit'`, f.issue.Key); err != nil {
		t.Fatalf("record the ordinary deployment role's type: %v", err)
	}
	deliverStart(t, f.pool, f.issue.Key, "a", "audit")
	mustTake(t, "the ordinary step's failure", f.complete("a", "audit", "audit", "fail", "audit-failed"))
	if a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]; a.State != record.TaskStopped || a.Place != stepPlace(1) || a.Counts.Pass != 0 ||
		!strings.Contains(a.StoppedReason, "no earlier step of the type implementation") {
		t.Fatalf("the ordinary failure left a %+v: want it stopped at step 1 with no return counted", a)
	}
	if told := noticesOf(t, f.pool, f.issue.Key, "task-stopped"); len(told) != 1 {
		t.Fatalf("the ordinary failure told its owner %+v: want one task-stopped notice", told)
	}
}

// A return fences a queued failed-step rerun: no agent started it, so it holds no
// return. It keeps no pass; its end notice and late-report refusal must not invent one.
// Control: omit endStaleRerun's ":no-pass" mark; the refusal describes a stale pass.
func TestAReturnEndsAFailedOwnAttestersRerunWithoutGivingItAPass(t *testing.T) {
	t.Parallel()
	f, apply := zJoinedImplementedWork(t)
	run := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", "critic")
	mustTake(t, "z's failure while the own rerun is queued", f.complete("z", claim.RoleTester, "tester", "fail", "z-failed"))
	a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]
	if a.Place != stepPlace(3) || a.Counts.Pass != 1 || a.RerunsStale {
		t.Fatalf("the external failure left a %+v: want step 3 with one return, unmarked", a)
	}
	if end := lastEndOfStep(t, f.pool, f.issue.Key, "a", 1); resultOf(end) != "stopped" {
		t.Fatalf("the unreported failed-step rerun ended %+v: want stopped", end)
	}
	if evidence, _ := evidenceOf(f.evidence(), "a", "a", 1); evidence.Verdict != "fail" {
		t.Fatalf("the fence changed the failed step's verdict: %+v", evidence)
	}
	var told bool
	for _, message := range attestationMessages(t, f.pool, f.issue.Key) {
		if message.Claim == agentClaim(t, f.issue.Key, "critic") && strings.Contains(message.Body, "RERUN_ENDED") {
			told = strings.Contains(message.Body, "after a failure with no earlier implementation step") && strings.Contains(message.Body, "keeps no pass")
		}
	}
	if !told {
		t.Fatal("the ended failed-step rerun was not told that it keeps no pass")
	}
	late := completedBy(t, f.issue.Key, "critic", "critic", "a", "pass")
	late.Entry, late.Commit, late.HandoffRecord = run.Entry.Entry, "implemented-a", "ended-report"
	result := apply("ended-report", late)
	if result.Refusal == nil || result.Refusal.Code != "RERUN_ENDED" || !strings.Contains(result.Refusal.Message, "keeps no pass") ||
		strings.Contains(result.Refusal.Message, "for a stale pass") {
		t.Fatalf("the stopped failed-step rerun's late report = %+v (refusal %+v): want RERUN_ENDED saying it keeps no pass", result, result.Refusal)
	}
}
