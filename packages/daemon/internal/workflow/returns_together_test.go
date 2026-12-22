package workflow

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAttestationReturnsTogether(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		walk func(*testing.T, bool)
		vary bool
	}{
		{"same_head_dependent_first", returnsAtOneHead, false},
		{"same_head_own_tester_first", returnsAtOneHead, true},
		{"queued_rerun_check_after_push", returnsOverRerun(false), false},
		{"queued_rerun_check_before_push", returnsOverRerun(false), true},
		{"working_rerun_check_after_push", returnsOverRerun(true), false},
		{"working_rerun_check_before_push", returnsOverRerun(true), true},
		{"shared_rework_rejection_first", returnsShareRework, false},
		{"shared_rework_review_report_first", returnsShareRework, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			row.walk(t, row.vary)
		})
	}
}

const (
	returnsSink  = "task-0"
	returnsInput = "task-1"
	returnsOwner = "task-2"
	returnsCI    = "ci"
)

const (
	returnsHead0 = "head-task-1"
	returnsHead1 = "input-last-pass"
)

type returnWalk struct {
	*attestationFixture
	apply func(string, intake.Fact) intake.Result
	seq   int64
}

func newReturnWalk(t *testing.T, tasks ...planTask) *returnWalk {
	t.Helper()
	f := newAttestationFixture(t, tasks...)
	return &returnWalk{attestationFixture: f, apply: applyFactsRaw(t, f.pool, f.engine), seq: 1000}
}

func (w *returnWalk) check(head string) {
	w.t.Helper()
	w.seq++
	id := fmt.Sprintf("check-state-%d", w.seq)
	mustTake(w.t, "CI passed at "+head, w.apply(id, intake.DispatchCheckState{
		Key: w.issue.Key, Repo: w.issue.GitHubRepo, Head: head, Mark: record.EventMark{Seq: w.seq, At: stepClock},
		Checks: []string{returnsCI}, Check: returnsCI, State: "yes", Roles: []string{"implementer", "tester", "reviewer"},
	}))
	if held, _ := heldStates(w.t, w.pool, w.issue.Key, head, id); held.States[returnsCI].State != "yes" {
		w.t.Fatalf("CI at head %s = %+v, want pass", head, held)
	}
}

func (w *returnWalk) push(task, head string, checkFirst bool) {
	w.t.Helper()
	if checkFirst {
		w.check(head)
	}
	pr := w.pulls[task]
	mustTake(w.t, task+" pushed "+head, w.apply("push-"+task+"-"+head, intake.PullRequestSynchronized{
		Repo: pr.Repo, Number: pr.Number, Branch: pr.Branch, Base: "main", Before: pr.HeadSHA, HeadSHA: head,
	}))
	pr.HeadSHA = head
	w.pulls[task] = pr
	if !checkFirst {
		w.check(head)
	}
}

func (w *returnWalk) take(task string, role claim.Role, place int) record.Run {
	w.t.Helper()
	start := deliverStart(w.t, w.pool, w.issue.Key, task, role)
	run := w.run(task, place)
	if run.Entry.Entry == 0 || run.Entry.Entry != start.Entry || run.Mark != record.RunOpen {
		w.t.Fatalf("%s step %d delivered entry %d, run = %+v; want an open run of that entry", task, place, start.Entry, run)
	}
	return run
}

func (w *returnWalk) run(task string, place int) record.Run {
	w.t.Helper()
	var run record.Run
	seedRecord(w.t, w.pool, func(tx pgx.Tx) error {
		var err error
		run, _, err = w.engine.store.LatestRun(w.t.Context(), tx, w.issue.Key, stepPlace(place).StepPlace(task))
		return err
	})
	return run
}

func (w *returnWalk) report(task string, run record.Run, head, verdict, report string, failed ...string) intake.Result {
	w.t.Helper()
	return w.apply(report, intake.HandoffComplete{
		Issue: w.issue.Key, Generation: w.issue.Generation, Task: task, Role: run.Role, Claim: run.Claim, Entry: run.Entry.Entry,
		Commit: head, Summary: report, Verdict: verdict, HandoffRecord: report, HandoffVersion: 1,
		Report: fmt.Sprintf(`{"finding":%q}`, report), FailedTasks: failed,
	})
}

func (w *returnWalk) working(task string, at phase.Phase, run record.Run) string {
	w.t.Helper()
	ctx := w.t.Context()
	st, err := store.Open(ctx, w.pool.Config().ConnString())
	if err != nil {
		w.t.Fatal(err)
	}
	defer st.Close()
	loc, err := fake.NewRuntime().Spawn(ctx, runtime.SpawnSpec{Claim: run.Claim, Generation: w.issue.Generation})
	if err != nil {
		w.t.Fatal(err)
	}
	session := "session-" + task
	delivery := supervise.Delivery{ID: fmt.Sprintf("turn:%s:%d", task, run.Entry.Entry),
		Phase: at, PlanTask: task, Generation: w.issue.Generation, Entry: run.Entry.Entry, Task: run.Entry.Task,
		QueuedAt: stepClock, DeliveredAt: stepClock, ConfirmedAt: stepClock, Prompted: true, Ran: true}
	c, err := st.AdmitClaim(ctx, supervise.Claim{Token: run.Claim, Project: "legion", Tree: w.issue.Tree, Issue: w.issue.Key,
		Role: run.Role, Generation: w.issue.Generation, State: supervise.StateWorking, Locator: &loc, Session: session,
		GivenEntry: run.Entry.Entry, LastTurnStart: stepClock, Pending: &delivery})
	if err != nil {
		w.t.Fatal(err)
	}
	if err := st.PutClaimAndDelivery(ctx, c, delivery); err != nil {
		w.t.Fatal(err)
	}
	return session
}

func (w *returnWalk) pass(task string, run record.Run, report string) {
	w.t.Helper()
	verdict := ""
	if run.Role == claim.RoleTester {
		verdict = "pass"
	}
	mustTake(w.t, report, w.report(task, run, w.pulls[task].HeadSHA, verdict, report))
	// The fixture's pushes are ordinary work. Give the real queued comparison
	// that answer before reading the next run.
	pr := w.pulls[task]
	var stored *record.PullRequest
	seedRecord(w.t, w.pool, func(tx pgx.Tx) error {
		var err error
		stored, err = w.engine.store.PullRequestByNumber(w.t.Context(), tx, pr.Repo, pr.Number)
		return err
	})
	if stored == nil {
		w.t.Fatalf("the completion lost the pull request of task %s", task)
	}
	if pending := stored.ForwardRead; pending != nil && pending.Carry && pending.Answer == nil {
		read := pending.ForwardMergeRead
		newWork := false
		mustTake(w.t, "the comparison reads new work", w.apply("forward-"+read.ID, intake.ForwardMergeComputed{
			Issue: w.issue.Key, Read: read, Answer: dispatch.ForwardMergeAnswer{Read: true, Base: "base-main",
				From: read.From, To: read.Head, BaseMergesOnly: &newWork, ConflictMerges: []string{}},
		}))
		applyInTx(w.t, w.pool, w.engine, func(ctx context.Context, tx pgx.Tx) error {
			return w.engine.coreEvents.Settle(ctx, tx, w.issue.Key, "forward-settle:"+read.ID)
		})
	}
}

func (w *returnWalk) tasks() map[string]record.PlanTask {
	w.t.Helper()
	return tasksOf(w.t, w.pool, w.engine, w.issue.Key)
}

func (w *returnWalk) signOff(event, task, head string) intake.Result {
	w.t.Helper()
	var entry record.StepEntry
	seedRecord(w.t, w.pool, func(tx pgx.Tx) error {
		var err error
		entry, err = w.engine.store.OpenStep(w.t.Context(), tx, w.issue.Key, w.issue.Generation, task)
		return err
	})
	return w.apply(event, intake.SignOff{Issue: w.issue.Key, Generation: w.issue.Generation, Task: task, Entry: entry, Head: head,
		By: claim.Token(treeRoleToken(w.t, w.issue.Key, claim.RoleArchitect))})
}

func (w *returnWalk) onlyReturn(task string, place, returns int, reports ...string) {
	w.t.Helper()
	got := w.tasks()[task]
	starts := taskStarts(w.t, w.pool, w.issue.Key, task)
	if got.State != record.TaskRunning || got.Place != stepPlace(place) || got.Counts.Pass != returns || len(starts) != 1 {
		w.t.Fatalf("%s after the return = %s at %+v, %d returns, queued starts %v; want only step %d ready, with %d returns",
			task, got.State, got.Place, got.Counts.Pass, starts, place, returns)
	}
	for _, report := range reports {
		if !strings.Contains(starts[0].Task, report) {
			w.t.Errorf("%s step %d's return omits %q: %s", task, place, report, starts[0].Task)
		}
	}
}

func openReturnPlan(t *testing.T, sameHead, checkFirst bool) (*returnWalk, record.Run, record.Run) {
	t.Helper()
	// The engine fixture takes the model's stored plan, independently of plan registration's
	// restriction on a role at two places. Task 0's acceptance is the merge gate's owner step.
	w := newReturnWalk(t,
		planTask{id: returnsSink, steps: []string{"tester", "acceptance:owner"}, agents: []claim.Agent{"test-0", "architect"},
			needs: []string{returnsInput, returnsOwner}, attests: []string{returnsInput}, state: record.TaskWaiting},
		planTask{id: returnsInput, steps: []string{"implementer", "tester", "implementer"}, agents: []claim.Agent{"impl-first", "test-1", "impl-last"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: returnsOwner, steps: []string{"acceptance:owner"}, agents: []claim.Agent{"architect"}, state: record.TaskDone, place: stepPlace(1)},
	)
	// Task 2 has already accepted the starting head. It supplies no new commit.
	seedRecord(t, w.pool, func(tx pgx.Tx) error {
		ctx := t.Context()
		if err := w.engine.store.SetPassedHead(ctx, tx, w.issue.Key, w.issue.Generation, returnsOwner, returnsHead0); err != nil {
			return err
		}
		return w.engine.store.SetJoinedHeads(ctx, tx, w.issue.Key, w.issue.Generation, returnsOwner, returnsHead0, nil)
	})
	for _, task := range []string{returnsSink, returnsInput, returnsOwner} {
		w.check(w.pulls[task].HeadSHA)
	}
	w.pass(returnsInput, w.take(returnsInput, claim.RoleImplementer, 1), "first-implementation")
	w.pass(returnsInput, w.take(returnsInput, claim.RoleTester, 2), "original-test-pass")
	last := w.take(returnsInput, claim.RoleImplementer, 3)
	joinedHead := returnsHead0
	if sameHead {
		joinedHead = returnsHead1
		w.push(returnsInput, returnsHead1, checkFirst)
	}
	w.pass(returnsInput, last, "last-implementation-pass")
	if state := w.tasks()[returnsInput]; state.State != record.TaskPassed || state.PassedHead != joinedHead {
		t.Fatalf("task 1's last pass = %s at %q, want passed at %s", state.State, state.PassedHead, joinedHead)
	}
	// Task 2 contributes no work; the join is at task 1's head.
	w.push(returnsSink, joinedHead, false)
	joinEnds(t, w.pool, w.engine, w.issue.Key, returnsSink)
	sink := w.take(returnsSink, claim.RoleTester, 1)
	if sink.StartCommit != joinedHead {
		t.Fatalf("task 0's tester started at %q, want %s", sink.StartCommit, joinedHead)
	}
	if !sameHead {
		w.push(returnsInput, returnsHead1, checkFirst)
	}
	stale := w.take(returnsInput, claim.RoleTester, 2)
	if stale.StartCommit != returnsHead1 {
		t.Fatalf("the stale-pass tester started at %q, want %s", stale.StartCommit, returnsHead1)
	}
	return w, sink, stale
}

func returnsAtOneHead(t *testing.T, ownFirst bool) {
	w, sink, stale := openReturnPlan(t, true, false)
	before := w.tasks()[returnsInput].Counts.Pass
	const own, dependent = "own-failure-report", "dependent-failure-report"
	ownFails := func() { mustTake(t, own, w.report(returnsInput, stale, "input-last-pass", "fail", own, returnsInput)) }
	dependentFails := func() {
		mustTake(t, dependent, w.report(returnsSink, sink, w.pulls[returnsSink].HeadSHA, "fail", dependent, returnsInput))
	}
	first, second := dependentFails, ownFails
	if ownFirst {
		first, second = second, first
	}
	first()
	if got := w.tasks()[returnsInput].Counts.Pass; got != before {
		t.Errorf("task 1 returned at the first report (%d to %d), before the second report of the same head", before, got)
	}
	second()
	w.onlyReturn(returnsInput, 1, before+1, own, dependent)
	w.pass(returnsInput, w.take(returnsInput, claim.RoleImplementer, 1), "first-implementation-redone")
	if starts := taskStarts(t, w.pool, w.issue.Key, returnsInput); len(starts) != 1 || starts[0].Role != claim.RoleTester {
		t.Fatalf("after step 1 passes, task 1's queued starts = %+v, want only its tester", starts)
	}
	w.pass(returnsInput, w.take(returnsInput, claim.RoleTester, 2), "tester-redone")
	if starts := taskStarts(t, w.pool, w.issue.Key, returnsInput); len(starts) != 1 || starts[0].Role != claim.RoleImplementer {
		t.Fatalf("after step 2 passes, task 1's queued starts = %+v, want only its second implementer", starts)
	}
	last := w.take(returnsInput, claim.RoleImplementer, 3)
	w.push(returnsInput, "input-coalesced-repair", false)
	w.pass(returnsInput, last, "second-implementation-redone")
	w.pass(returnsInput, w.take(returnsInput, claim.RoleTester, 2), "tester-passes-coalesced-repair")
	w.finishReturnPlan(sink)
}

func returnsOverRerun(working bool) func(*testing.T, bool) {
	return func(t *testing.T, checkFirst bool) {
		w, sink, stale := openReturnPlan(t, false, checkFirst)
		beforeFirstFailure := w.tasks()[returnsInput].Counts.Pass
		mustTake(t, "stale tester fails at H1", w.apply("own-first-rerun-fails", intake.HandoffComplete{
			Issue: w.issue.Key, Generation: w.issue.Generation, Task: returnsInput, Role: stale.Role, Claim: stale.Claim, Entry: stale.Entry.Entry,
			Commit: returnsHead1, Summary: "own-first-rerun-fails", Verdict: "fail", HandoffRecord: "own-first-rerun-fails",
			HandoffVersion: 1, Report: `{"finding":"own-first-rerun-fails"}`, FailedTasks: []string{returnsInput},
			AttestationRead: &intake.AttestationRead{Task: returnsInput, Position: 2, Entry: stale.Entry.Entry,
				Head: returnsHead1, Inputs: map[string]string{returnsInput: returnsHead1}},
		}))
		w.onlyReturn(returnsInput, 1, beforeFirstFailure+1, "own-first-rerun-fails")
		w.pass(returnsInput, w.take(returnsInput, claim.RoleImplementer, 1), "first-implementation-rerun")
		w.pass(returnsInput, w.take(returnsInput, claim.RoleTester, 2), "prior-tester-pass")
		last := w.take(returnsInput, claim.RoleImplementer, 3)
		w.push(returnsInput, "input-first-repair", checkFirst)
		w.pass(returnsInput, last, "first-repair-passed")
		queued := w.run(returnsInput, 2)
		if starts := startsOfTask(t, w.pool, w.issue.Key, claim.RoleTester, returnsInput); len(starts) != 1 || queued.StartCommit != "input-first-repair" {
			t.Fatalf("second stale-pass rerun = %+v, queued starts = %+v; want one new-head test not yet delivered", queued, starts)
		}
		prior := taskRoleRow(t, w.pool, w.engine, w.issue.Key, returnsInput, claim.RoleTester)
		var session string
		if working {
			queued = w.take(returnsInput, claim.RoleTester, 2)
			session = w.working(returnsInput, phase.Testing, queued)
		}
		if source := w.tasks()[returnsSink].JoinedInputs[returnsInput]; source != returnsHead0 {
			t.Fatalf("the delayed tester's join reads task 1 at %q, want H0 %s", source, returnsHead0)
		}
		before := w.tasks()[returnsInput].Counts.Pass
		const dependent = "dependent-old-head-fails"
		mustTake(t, dependent, w.report(returnsSink, sink, returnsHead0, "fail", dependent, returnsInput))
		w.onlyReturn(returnsInput, 3, before+1, dependent)
		if starts := startsOfTask(t, w.pool, w.issue.Key, claim.RoleTester, returnsInput); !working && len(starts) != 0 {
			t.Errorf("the old tester is still ready after the return; only the implementation step may start")
		}
		if ended := w.run(returnsInput, 2); ended.Ref != queued.Ref || ended.Mark == record.RunOpen {
			t.Errorf("the rerun on the displaced head did not end: %+v", ended)
		}
		if got := taskRoleRow(t, w.pool, w.engine, w.issue.Key, returnsInput, claim.RoleTester); got.Verdict != prior.Verdict || got.HandoffCommit != prior.HandoffCommit {
			t.Errorf("the ended rerun replaced the prior tester pass: before %+v; after %+v", prior, got)
		}
		if working {
			messages := attestationMessages(t, w.pool, w.issue.Key)
			ended := false
			for _, msg := range messages {
				ended = ended || msg.Claim == queued.Claim && strings.Contains(msg.Body, "ended") && strings.Contains(msg.Body, "return")
			}
			if !ended {
				t.Errorf("the tester's claim got no message saying that the return ended its run: %+v", messages)
			}
			var after string
			if err := w.pool.QueryRow(t.Context(), `select session from claims where token = $1`, queued.Claim).Scan(&after); err != nil || after != session {
				t.Errorf("the tester's session after the return = %q (%v), want %q", after, err, session)
			}
			if got := w.report(returnsInput, queued, "input-first-repair", "pass", "late-rerun-pass"); got.Refusal == nil {
				t.Errorf("the late pass of the ended run was not refused: %+v", got)
			}
			if got := taskRoleRow(t, w.pool, w.engine, w.issue.Key, returnsInput, claim.RoleTester); got.HandoffCommit == "input-first-repair" && got.Verdict == "pass" {
				t.Error("the tester kept a pass at the head that does not contain the rework")
			}
		}
		last = w.take(returnsInput, claim.RoleImplementer, 3)
		w.push(returnsInput, "input-second-repair", checkFirst)
		w.pass(returnsInput, last, "second-repair-passed")
		again := w.take(returnsInput, claim.RoleTester, 2)
		if again.Entry.Entry == queued.Entry.Entry || again.StartCommit != "input-second-repair" || again.Claim != queued.Claim {
			t.Fatalf("tester after rework = %+v, want new entry at input-second-repair for %s", again, queued.Claim)
		}
		w.pass(returnsInput, again, "tester-passes-rework")
		w.finishReturnPlan(sink)
	}
}

func (w *returnWalk) finishReturnPlan(old record.Run) {
	w.t.Helper()
	t := w.t
	w.push(returnsSink, "joined-rework", false)
	joinEnds(t, w.pool, w.engine, w.issue.Key, returnsSink)
	again := w.take(returnsSink, claim.RoleTester, 1)
	if again.Entry.Entry == old.Entry.Entry || again.StartCommit != "joined-rework" || again.Claim != old.Claim {
		t.Fatalf("task 0's read after rework = %+v, want a new read of the joined rework in the same session", again)
	}
	w.pass(returnsSink, again, "dependent-passes-rework")
	proveTaskHead(t, w.pool, w.engine, w.issue.Key, returnsInput)
	mustTake(t, "owner accepts task 0", w.signOff("owner-accepts", returnsSink, ""))
	proveTaskHead(t, w.pool, w.engine, w.issue.Key, returnsSink)
	if tasks := w.tasks(); tasks[returnsSink].Place.Kind != record.PlaceMerge {
		t.Fatalf("task 0 did not reach its merge after sign-off and ancestry read: task 0=%+v; task 1=%+v; task 2=%+v",
			tasks[returnsSink], tasks[returnsInput], tasks[returnsOwner])
	}
	pr := w.pulls[returnsSink]
	mustTake(t, "task 0 merges", w.apply("return-plan-merged", intake.PullRequestMerged{Repo: pr.Repo, Number: pr.Number,
		HeadSHA: pr.HeadSHA, Base: "main", MergeSHA: "merged-rework", MergedAt: stepClock}))
	mustTake(t, "issue's close checks", w.apply("return-plan-close", passingRead(w.issue.Key, w.issue.Generation)))
	check := productionCheck(t, w.pool, w.issue.Key)
	if check == nil || !check.LookOpen || check.MergeSHA != "merged-rework" {
		t.Fatalf("the fixture's post-merge production check is %+v, want an open look at merged-rework", check)
	}
	mustTake(t, "production check passes at the merge", w.apply("return-plan-production-pass", intake.CheckReport{
		Issue: w.issue.Key, Look: check.Looks, OpenedAt: check.OpenedAt, Verdict: "pass", Summary: "the merged work passes",
	}))
	read := passingRead(w.issue.Key, w.issue.Generation)
	read.ReadAt = read.ReadAt.Add(time.Second)
	mustTake(t, "issue closes after the production pass", w.apply("return-plan-close-after-pass", read))
	for _, id := range []string{returnsInput, returnsSink} {
		if got := w.tasks()[id]; got.State != record.TaskDone {
			t.Errorf("%s after the repaired plan merged = %s, want done", id, got.State)
		}
	}
	if got := issueOf(t, w.pool, w.engine, w.issue.Key); got.Phase != phase.Done || got.Status != "done" {
		t.Errorf("the issue after the repaired plan merged = %s/%s, want done/done", got.Phase, got.Status)
	}
}

func returnsShareRework(t *testing.T, reportFirst bool) {
	w := newReturnWalk(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"impl-b"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "t", steps: []string{"tester"}, agents: []claim.Agent{"test-t"}, needs: []string{"a"}, attests: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "r", steps: []string{"reviewer"}, agents: []claim.Agent{"rev-r"}, needs: []string{"a", "b"}, attests: []string{"a", "b"}, state: record.TaskRunning, place: stepPlace(1)},
	)
	for _, task := range []string{"a", "b", "t", "r"} {
		w.check(w.pulls[task].HeadSHA)
	}
	tester, reviewer := w.take("t", claim.RoleTester, 1), w.take("r", claim.RoleReviewer, 1)
	mustTake(t, "T fails A", w.report("t", tester, "head-t", "fail", "tester-failed-a", "a"))
	w.onlyReturn("a", 1, 1, "tester-failed-a")
	implementer := w.take("a", claim.RoleImplementer, 1)
	w.working("a", phase.Implementing, implementer)

	const report, reason = "reviewer-failed-a", "The first change missed the malformed input."
	const shared = "Task r failed task a at head head-a and shares the return already under way."
	pr := w.pulls["r"]
	reportR := func() { mustTake(t, "R reports failing A", w.report("r", reviewer, pr.HeadSHA, "fail", report, "a")) }
	rejectR := func() {
		mustTake(t, "R rejects its read of A", w.apply("R-rejects", intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number,
			State: "changes_requested", CommitID: pr.HeadSHA, HeadSHA: pr.HeadSHA, Author: "maintainer", AuthorCanWrite: true, Body: reason}))
	}
	if reportFirst {
		reportR()
		rejectR()
	} else {
		rejectR()
		reportR()
	}
	if got := w.tasks()["a"]; got.Counts.Pass != 1 || w.run("a", 1).Ref != implementer.Ref || len(taskStarts(t, w.pool, w.issue.Key, "a")) != 0 {
		t.Errorf("R's report restarted rework on A: %d returns at %+v, want one and the existing implementation run", got.Counts.Pass, got.Place)
	}
	var messages []string
	for _, msg := range attestationMessages(t, w.pool, w.issue.Key) {
		if msg.Claim == implementer.Claim && strings.Contains(msg.Body, report) && strings.Contains(msg.Body, "review version 1") {
			messages = append(messages, msg.Body)
		}
	}
	if len(messages) != 1 {
		t.Errorf("A's implementer got %d Envoy messages carrying R's report, want one: %v", len(messages), messages)
	} else if !strings.HasPrefix(messages[0], shared) {
		t.Errorf("A's implementer got %q, want the message to begin with %q", messages[0], shared)
	}
	var carried []string
	seedRecord(t, w.pool, func(tx pgx.Tx) error {
		var err error
		carried, err = w.engine.store.SharedReturnReports(t.Context(), tx, implementer.Ref, "head-a")
		return err
	})
	if len(carried) != 1 || !strings.HasPrefix(carried[0], shared) || !strings.Contains(carried[0], report) {
		t.Fatalf("the original run's task text supplement = %q, want one beginning with %q and carrying R's report", carried, shared)
	}
	w.push("a", "a-reworked", false)
	w.pass("a", implementer, "a-rework-passes")
	for _, previous := range []struct {
		task string
		run  record.Run
	}{{"t", tester}, {"r", reviewer}} {
		fresh := previous.task + "-joined-reworked-a"
		w.push(previous.task, fresh, false)
		joinEnds(t, w.pool, w.engine, w.issue.Key, previous.task)
		again := w.take(previous.task, previous.run.Role, 1)
		if again.Entry.Entry == previous.run.Entry.Entry || again.Claim != previous.run.Claim || again.StartCommit != fresh {
			t.Errorf("%s's resumed attestation = %+v, want a fresh entry at %s on %s", previous.task, again, fresh, previous.run.Claim)
		}
		onTask(t, w.pool, w.engine, w.issue.Key, previous.task, func(_ context.Context, _ pgx.Tx, s TaskScope) error {
			row, _ := s.plan.TaskOf(previous.task)
			if got := row.JoinedInputs["a"]; got != "a-reworked" {
				t.Errorf("%s's resumed attestation joins A at %q, want a-reworked", previous.task, got)
			}
			return nil
		})
	}
}
