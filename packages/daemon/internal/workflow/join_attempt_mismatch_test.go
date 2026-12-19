package workflow

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// INFRA-6532: can the join attempt the workflow asks and the one the store holds disagree after a
// fact by a route other than a late completion? On #10082 the workflow core raises a task's join
// attempt (rejoinAttester) and queues the join at it (the join carrier), and the adapter's save
// writes the attempt only where the task's wait changed (corerun/workflowcore/save.go:265): a task
// that waits for its join before the fact and again after it keeps the store's attempt, while its
// join is queued at the core's. Main's engine raises the attempt in the store and queues the join
// at what the store answered. ClassifyLateCompletion found the mismatch on #10082 through a late
// completion; the tests below drive every other route that moves a task and joins it again, or
// changes its join attempt, through the engine's real facts, and read after each fact:
//
//   - the store's join attempt, by a fresh load of the task (tasksOf);
//   - the join attempt the workflow asked last: the newest task_branch row of the issue's
//     generation queued for the task (mmRows), which #10082's core queues at the attempt it raised;
//   - whether that row acts (the outbox's taskBranch: the task runs, waits for its join and stands
//     at the row's attempt).
//
// mmAgree fails where a join is queued above the store's attempt, or where the task waits for its
// join and the newest join queued is not at the store's attempt. The late completion is the
// control: mmAgree must fail on it on #10082 (TestJoinAttemptMismatchControlLateCompletion).

// mmRow is one join the workflow asked of a task: a task_branch row of the outbox that joins (a
// read of attestations is no join), with its generation and attempt.
type mmRow struct {
	Generation uint64
	Attempt    int
}

// mmRows is each join asked of task of key, oldest first.
func mmRows(t *testing.T, pool *pgxpool.Pool, key, task string) []mmRow {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select coalesce((payload->>'generation')::bigint, 0), coalesce((payload->>'attempt')::bigint, 0)
		from outbox where kind = 'task_branch' and issue = $1 and payload->>'task' = $2
		and coalesce((payload->>'readAttestations')::boolean, false) = false order by id`, key, task)
	if err != nil {
		t.Fatalf("read the joins asked of task %s of %s: %v", task, key, err)
	}
	asked, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (mmRow, error) {
		var generation, attempt int64
		err := row.Scan(&generation, &attempt)
		return mmRow{Generation: uint64(generation), Attempt: int(attempt)}, err
	})
	if err != nil {
		t.Fatalf("read the joins asked of task %s of %s: %v", task, key, err)
	}
	return asked
}

// mmAgree reads, after what, task id of key by a fresh load of the store and the joins asked of it,
// logs both, and fails unless they agree: no join of the issue's generation is asked at an attempt
// above the store's, and where the store says the task runs and waits for its join, the newest join
// of the issue's generation is at the store's attempt, so it acts. It answers the task as the fresh
// load read it.
func mmAgree(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, id, what string) record.PlanTask {
	t.Helper()
	generation := issueOf(t, pool, engine, key).Generation
	task := tasksOf(t, pool, engine, key)[id]
	rows := mmRows(t, pool, key, id)
	var newest mmRow
	asked := false
	var above []mmRow
	for _, row := range rows {
		if row.Generation != generation {
			continue
		}
		newest, asked = row, true
		if row.Attempt > task.JoinAttempt {
			above = append(above, row)
		}
	}
	waits := task.State == record.TaskRunning && task.StepWait == record.StepWaitJoin
	acts := asked && waits && task.JoinAttempt == newest.Attempt
	t.Logf("%s: issue in %s; %s = state %s, place %+v, wait %q, pass %d, joined head %q; the store's join attempt (a fresh load) %d; the joins asked of %s (generation, attempt), oldest first: %v; the newest of generation %d: attempt %d (asked %t), acts %t",
		what, issueAt(t, pool, key), id, task.State, task.Place, task.StepWait, task.Counts.Pass, task.JoinedHead, task.JoinAttempt, id, rows,
		generation, newest.Attempt, asked, acts)
	if len(above) > 0 {
		t.Errorf("%s: the join of %s is asked at %v, above the store's join attempt %d: the store never wrote that attempt, so that join does not act",
			what, id, above, task.JoinAttempt)
	}
	if waits && !acts {
		t.Errorf("%s: %s waits for its join at the store's attempt %d, and the newest join asked at generation %d is at attempt %d (asked %t): no queued join acts",
			what, id, task.JoinAttempt, generation, newest.Attempt, asked)
	}
	return task
}

// mmAnswer says how the workflow answered a fact: taken, or refused with the refusal's status, code
// and words, and whether the refusal left the fact's key unspent.
func mmAnswer(result intake.Result) string {
	if result.Refusal == nil {
		return fmt.Sprintf("taken (duplicate %t)", result.Duplicate)
	}
	return fmt.Sprintf("refused %d %s (unspent %t): %s", result.Refusal.Status, result.Refusal.Code, result.Unspent, result.Refusal.Message)
}

// mmFixture: on a plan that attests, A implements and passed at head-a; C needs A and runs the
// step at place at of its line (words, agents), the run of that step open; D reviews A and runs; Z
// needs C and waits. It answers the fixture and the apply of its facts.
func mmFixture(t *testing.T, words string, agents []claim.Agent, at int) (*attestationFixture, func(string, intake.Fact) intake.Result) {
	t.Helper()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: strings.Fields(words), agents: agents, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(at)},
		planTask{id: "d", steps: []string{"reviewer"}, agents: []claim.Agent{"rev-d"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "z", steps: []string{"implementer"}, agents: []claim.Agent{"impl-z"}, needs: []string{"c"}, state: record.TaskWaiting})
	return f, applyFactsRaw(t, f.pool, f.engine)
}

// mmReview is a maintainer's review of task's pull request of f at head (its pull request's seeded
// head where head is ""), of state, with GitHub's review id.
func mmReview(f *attestationFixture, task string, id int64, head, state, body string) intake.PullRequestReview {
	pr := f.pulls[task]
	if head == "" {
		head = pr.HeadSHA
	}
	return intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number, ID: id, SubmittedAt: stepClock.Add(time.Duration(id) * time.Minute),
		State: state, CommitID: head, HeadSHA: head, Author: "maintainer", AuthorCanWrite: true, Body: body}
}

// mmReport is the completion of task's step of role by agent's claim at commit, under the handoff
// record handoff, with verdict, of the run of entry (the role's current run of task where entry is
// 0), naming failed.
func mmReport(t *testing.T, f *attestationFixture, task string, role claim.Role, agent claim.Agent, commit, handoff, verdict string, entry int64, failed ...string) intake.HandoffComplete {
	t.Helper()
	report := completedBy(t, f.issue.Key, role, agent, task, verdict)
	if entry == 0 {
		entry = taskRoleRun(t, f.pool, f.engine, f.issue.Key, task, role).Entry.Entry
	}
	report.Commit, report.HandoffRecord, report.Entry, report.FailedTasks = commit, handoff, entry, failed
	return report
}

// mmPassA: the outbox runs the start of A's implementer, which passes A again at head, pushed to
// A's pull request first where that stands at before, under the handoff record handoff.
func mmPassA(t *testing.T, f *attestationFixture, apply func(string, intake.Fact) intake.Result, before, head, handoff string) {
	t.Helper()
	key := f.issue.Key
	deliverStart(t, f.pool, key, "a", claim.RoleImplementer)
	if head != before {
		pullA := f.pulls["a"]
		mustTake(t, "A's push of "+head, apply("a-push-"+head, intake.PullRequestSynchronized{
			Repo: pullA.Repo, Number: pullA.Number, Branch: pullA.Branch, Before: before, HeadSHA: head}))
	}
	mustTake(t, "A's implementation at "+head, apply(handoff, mmReport(t, f, "a", claim.RoleImplementer, "impl-a", head, handoff, "", 0)))
}

// mmFailA: a maintainer requests changes on D's pull request, which fails A (rejectedAttestation):
// A goes back to its implementation.
func mmFailA(t *testing.T, f *attestationFixture, apply func(string, intake.Fact) intake.Result, id int64) {
	t.Helper()
	mustTake(t, "a maintainer's request for changes on D's pull request", apply(fmt.Sprintf("review-d-%d", id),
		mmReview(f, "d", id, "", "changes_requested", "A fails.")))
	if a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]; a.State != record.TaskRunning {
		t.Fatalf("setup: after the request for changes on D, A = state %s, place %+v; want it back at its implementation", a.State, a.Place)
	}
}

// The control: ClassifyLateCompletion's late completion, the one route known to reach the mismatch
// on #10082. Each case must fail mmAgree there: the instrument can see the mismatch.
//
//   - A rejoined task's planner (the planner-rejoin case): C runs its planner's step, D's request
//     for changes fails A, A passes again at head-a2, and the settle joins C again at place 1, which
//     ends the run of C's step. C's worker completes that run: the core moves C to its acceptance
//     and the same report's settle joins it again at place 1, so the task waits before the fact and
//     after it, and the save writes no attempt.
//   - A re-added task's planner (ProgressProof's ReportG2): X is stopped at its planner, removed by
//     version 2 and given again by version 3, so it waits for its first join at place 1, and its
//     worker completes the run the stop ended. On the line planner, acceptance, reviewer the core
//     moves X to its acceptance and the same settle joins it again at its reviewer, its first
//     attesting step: the task waits before the fact and after it at another place, so the save
//     writes the move (record.MoveTask, which ends the store's wait) and no wait. On the line
//     planner, reviewer, acceptance the move owes X's reviewer a start and the same settle's rejoin
//     withdraws it: logged, whatever the apply answers.
func TestJoinAttemptMismatchControlLateCompletion(t *testing.T) {
	t.Parallel()
	t.Run("a rejoined task's planner, joined again at the same place", func(t *testing.T) {
		t.Parallel()
		f, apply := mmFixture(t, "planner acceptance:owner", []claim.Agent{"plan-c", "owner"}, 1)
		key := f.issue.Key
		entry := taskRoleRun(t, f.pool, f.engine, key, "c", claim.RolePlanner).Entry.Entry
		mmFailA(t, f, apply, 11)
		mmPassA(t, f, apply, "head-a", "head-a2", "a-again")
		if c := mmAgree(t, f.pool, f.engine, key, "c", "after A passed again (the settle joins C again)"); c.StepWait != record.StepWaitJoin {
			t.Fatalf("setup: C = state %s, place %+v, wait %q; want it joined again", c.State, c.Place, c.StepWait)
		}
		result := apply("c-late", mmReport(t, f, "c", claim.RolePlanner, "plan-c", "head-c", "c-late", "", entry))
		t.Logf("the completion of the run of entry %d the rejoin ended: %s", entry, mmAnswer(result))
		mmAgree(t, f.pool, f.engine, key, "c", "after the late completion")
	})
	for _, line := range []struct {
		name   string
		words  string
		agents []claim.Agent
	}{
		{name: "a re-added task's planner, joined again at its reviewer after its acceptance", words: "planner acceptance:owner reviewer",
			agents: []claim.Agent{"plan-x", "owner", "rev-x"}},
		{name: "a re-added task's planner, then its reviewer whose agent is free", words: "planner reviewer acceptance:owner",
			agents: []claim.Agent{"plan-x", "rev-x", "owner"}},
	} {
		t.Run(line.name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
				planTask{id: "b", steps: []string{"implementer:b"}, agents: []claim.Agent{"impl-b"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "x", steps: strings.Fields(line.words), agents: line.agents, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
			key, apply := f.issue.Key, applyFactsRaw(t, f.pool, f.engine)
			run := taskRoleRun(t, f.pool, f.engine, key, "x", claim.RolePlanner)
			mustTake(t, "the owner's stop of X", apply("stop-x", intake.TaskStopped{Issue: key, Task: "x",
				By: claim.Token(treeRoleToken(t, key, claim.RoleArchitect)), Generation: f.issue.Generation}))
			steps, err := plan.ParseSteps(line.words)
			if err != nil {
				t.Fatal(err)
			}
			blocks := []plan.Task{block("a", ""), block("b", "")}
			mustTake(t, "version 2, which removes X", apply("version-2", laterVersion(t, key, f.issue.Generation, 2, blocks...)))
			mustTake(t, "version 3, which gives X again", apply("version-3", laterVersion(t, key, f.issue.Generation, 3,
				append(blocks, plan.Task{ID: "x", Text: "Do x.", Needs: []string{"a"}, Steps: steps})...)))
			if x := mmAgree(t, f.pool, f.engine, key, "x", "after version 3 (X waits for its first join)"); x.StepWait != record.StepWaitJoin {
				t.Fatalf("setup: X = state %s, place %+v, wait %q; want it waiting for its first join", x.State, x.Place, x.StepWait)
			}
			late := completedBy(t, key, claim.RolePlanner, "plan-x", "x", "")
			late.HandoffRecord, late.Entry = "x-late", run.Entry.Entry
			result := apply("x-late", late)
			t.Logf("the completion of the run of entry %d the stop ended: %s; X's starts %d", run.Entry.Entry, mmAnswer(result),
				len(taskStarts(t, f.pool, key, "x")))
			mmAgree(t, f.pool, f.engine, key, "x", "after the late completion")
		})
	}
}

// An on-time completion that moves a task, and the settle that joins it again. C runs its planner's
// step, its run open, and D's request for changes sends A back, so C's join takes no passed head of
// A and no settle joins C. C's worker completes the open run: C moves to its acceptance. The settle
// of that report joins nothing (A has not passed), and the rejoin comes with A's pass at head-a2: C,
// at its acceptance with no wait, goes back to place 1 and waits for its join. A same-fact rejoin
// after an on-time completion is unreachable: the condition the settle reads after the move (A
// passed, C's join not current, C not blocked) held before the move too, and the settle of the fact
// that made it hold would have joined C again already, ending the run the completion reports.
func TestJoinAttemptMismatchOnTimeCompletion(t *testing.T) {
	t.Parallel()
	f, apply := mmFixture(t, "planner acceptance:owner", []claim.Agent{"plan-c", "owner"}, 1)
	key := f.issue.Key
	mmFailA(t, f, apply, 11)
	run := taskRoleRun(t, f.pool, f.engine, key, "c", claim.RolePlanner)
	if run.Mark != record.RunOpen {
		t.Fatalf("setup: the run of C's planner = entry %d, mark %s; want it open", run.Entry.Entry, run.Mark)
	}
	result := apply("c-on-time", mmReport(t, f, "c", claim.RolePlanner, "plan-c", "head-c", "c-on-time", "", run.Entry.Entry))
	t.Logf("C's on-time completion of entry %d: %s", run.Entry.Entry, mmAnswer(result))
	if c := mmAgree(t, f.pool, f.engine, key, "c", "after C's on-time completion"); c.Place != stepPlace(2) {
		t.Fatalf("setup: C = state %s, place %+v, wait %q; want it moved to its acceptance", c.State, c.Place, c.StepWait)
	}
	mmPassA(t, f, apply, "head-a", "head-a2", "a-again")
	if c := mmAgree(t, f.pool, f.engine, key, "c", "after A passed again (the settle joins C again)"); c.StepWait != record.StepWaitJoin {
		t.Errorf("C after A passed again = state %s, place %+v, wait %q; want it joined again: the route was not driven", c.State, c.Place, c.StepWait)
	}
}

// An engine move, and the settle's rejoin after it. Each move is the engine's (it writes the store
// itself), and the core's settle of the same fact, or of a later one, joins the task again:
//
//   - the owner's sign-off: C completes its planner on time and stands at its acceptance; its owner
//     signs it off, so C passed; D's request for changes sends A back, and A's pass at head-a2 joins
//     C again from passed;
//   - a review: C, which reviews A, is joined again at its reviewer (mmRejoinedReviewer) and waits
//     for that join; a maintainer's request for changes on C's pull request returns A and puts C in
//     its attestation wait over its join wait; A's pass joins C again;
//   - the backward move: C, on the line planner, reviewer, acceptance, stands at its reviewer, its
//     first attesting step; D's request for changes sends A back and A's pass at head-a2 joins C
//     again there, so C waits for its join at place 2. C's reviewer moves C back to its planner,
//     which ends the wait, and the same fact's settle joins C again at its reviewer.
func TestJoinAttemptMismatchEngineMoveThenRejoin(t *testing.T) {
	t.Parallel()
	t.Run("the owner's sign-off", func(t *testing.T) {
		t.Parallel()
		f, apply := mmFixture(t, "planner acceptance:owner", []claim.Agent{"plan-c", "owner"}, 1)
		key := f.issue.Key
		mustTake(t, "C's on-time completion", apply("c-on-time", mmReport(t, f, "c", claim.RolePlanner, "plan-c", "head-c", "c-on-time", "", 0)))
		mmAgree(t, f.pool, f.engine, key, "c", "after C's on-time completion")
		signOff := rootsSignOff(t, f.pool, f.engine, key)
		signOff.Task = "c"
		result := apply("sign-off-c", signOff)
		t.Logf("the owner's sign-off of C: %s", mmAnswer(result))
		if c := mmAgree(t, f.pool, f.engine, key, "c", "after the owner's sign-off of C"); c.State != record.TaskPassed {
			t.Fatalf("setup: C = state %s, place %+v; want it passed by the sign-off", c.State, c.Place)
		}
		mmFailA(t, f, apply, 11)
		mmAgree(t, f.pool, f.engine, key, "c", "after D's request for changes sends A back")
		mmPassA(t, f, apply, "head-a", "head-a2", "a-again")
		if c := mmAgree(t, f.pool, f.engine, key, "c", "after A passed again (the settle joins C again from passed)"); c.StepWait != record.StepWaitJoin {
			t.Errorf("C after A passed again = state %s, place %+v, wait %q; want it joined again: the route was not driven", c.State, c.Place, c.StepWait)
		}
	})
	t.Run("a request for changes during the rejoin's join", func(t *testing.T) {
		t.Parallel()
		r := mmRejoinedReviewer(t)
		f, apply, key := r.f, r.apply, r.f.issue.Key
		result := apply("review-2", mmReview(f, "c", 2, "head-c", "changes_requested", "Again."))
		t.Logf("the second request for changes on C's pull request: %s", mmAnswer(result))
		mmAgree(t, f.pool, f.engine, key, "c", "after the second request for changes (C waits for its attestation over its join)")
		mmPassA(t, f, apply, "head-a", "head-a", "a-third")
		if c := mmAgree(t, f.pool, f.engine, key, "c", "after A passed a third time (the settle joins C again)"); c.StepWait != record.StepWaitJoin ||
			c.JoinAttempt <= r.before.JoinAttempt {
			t.Errorf("C after A passed a third time = state %s, place %+v, wait %q, attempt %d; want it joined again after attempt %d: the route was not driven",
				c.State, c.Place, c.StepWait, c.JoinAttempt, r.before.JoinAttempt)
		}
	})
	t.Run("the backward move of a task waiting for its join", func(t *testing.T) {
		t.Parallel()
		f, apply := mmFixture(t, "planner reviewer acceptance:owner", []claim.Agent{"plan-c", "rev-c", "owner"}, 2)
		key := f.issue.Key
		mmFailA(t, f, apply, 11)
		mmPassA(t, f, apply, "head-a", "head-a2", "a-again")
		before := mmAgree(t, f.pool, f.engine, key, "c", "after A passed again (the settle joins C again at its reviewer)")
		if before.StepWait != record.StepWaitJoin || before.Place != stepPlace(2) {
			t.Fatalf("setup: C = state %s, place %+v, wait %q; want it waiting for its join at its reviewer, place 2", before.State, before.Place, before.StepWait)
		}
		result := apply("c-back", intake.BackwardMove{Issue: key, Requester: claim.RoleReviewer, To: phase.Planning,
			Reason: "the plan misses a case", By: agentClaim(t, key, "rev-c"), Generation: f.issue.Generation, Task: "c"})
		t.Logf("C's reviewer's move of C back to its planner: %s", mmAnswer(result))
		c := mmAgree(t, f.pool, f.engine, key, "c", "after the backward move (the settle joins C again)")
		if result.Refusal == nil && (c.StepWait != record.StepWaitJoin || c.JoinAttempt <= before.JoinAttempt) {
			t.Errorf("C after the backward move = state %s, place %+v, wait %q, attempt %d; want it joined again after attempt %d: the route was not driven",
				c.State, c.Place, c.StepWait, c.JoinAttempt, before.JoinAttempt)
		}
	})
}

// mmRejoinedReviewer is a task C that the settle joined again at its reviewer, waiting for that join:
// its fixture, the apply of its facts, and C as the rejoin left it.
type mmRejoined struct {
	f      *attestationFixture
	apply  func(string, intake.Fact) intake.Result
	before record.PlanTask
}

// mmRejoinedReviewer: C reviews A and implements nothing; Z needs C. A maintainer requests changes on
// C's pull request at head-c, which fails A: A goes back to its implementation and C waits for its
// attestation. C's reviewer reports at head-c, and A's implementer passes A again at head-a. The
// settle of A's pass joins C again at its reviewer (the waiting branch: C waits for its attestation
// at a step whose work stands and requested changes): C runs there and waits for its join.
func mmRejoinedReviewer(t *testing.T) mmRejoined {
	t.Helper()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"reviewer"}, agents: []claim.Agent{"rev-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "z", steps: []string{"implementer"}, agents: []claim.Agent{"impl-z"}, needs: []string{"c"}, state: record.TaskWaiting})
	r := mmRejoined{f: f, apply: applyFactsRaw(t, f.pool, f.engine)}
	key := f.issue.Key
	mustTake(t, "the first request for changes on C's pull request", r.apply("review-1", mmReview(f, "c", 1, "head-c", "changes_requested", "A fails.")))
	if c := mmAgree(t, f.pool, f.engine, key, "c", "after the first request for changes"); c.StepWait != record.StepWaitAttestation {
		t.Fatalf("setup: C = state %s, wait %q; want it waiting for its attestation", c.State, c.StepWait)
	}
	mustTake(t, "C's reviewer's report", r.apply("c-review", mmReport(t, f, "c", claim.RoleReviewer, "rev-c", "head-c", "c-review", "", 0)))
	mmAgree(t, f.pool, f.engine, key, "c", "after C's reviewer's report")
	mmPassA(t, f, r.apply, "head-a", "head-a", "a-again")
	r.before = mmAgree(t, f.pool, f.engine, key, "c", "after A passed again (the waiting branch joins C again)")
	if r.before.State != record.TaskRunning || r.before.Place != stepPlace(1) || r.before.StepWait != record.StepWaitJoin {
		t.Fatalf("setup: C = state %s, place %+v, wait %q; want it joined again at its reviewer", r.before.State, r.before.Place, r.before.StepWait)
	}
	return r
}

// The waiting-branch rejoin (the core's settleAttestations on a task waiting for its attestation at a
// step whose work stands and failed): C's tester's on-time fail names A failed, which returns A and
// puts C in its attestation wait (returnAttested); A's pass at head-a2 joins C again. The case
// beside it is the same rejoin after a maintainer's request for changes on a reviewer's task
// (mmRejoinedReviewer). A reviewer's report naming an input failed decides no round alone (it
// tells the owner the review is stuck), so the on-time case is a tester's.
func TestJoinAttemptMismatchWaitingBranchRejoin(t *testing.T) {
	t.Parallel()
	t.Run("after its tester's fail naming A", func(t *testing.T) {
		t.Parallel()
		f := newAttestationFixture(t,
			planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
			planTask{id: "c", steps: []string{"tester", "acceptance:owner"}, agents: []claim.Agent{"test-c", "owner"}, needs: []string{"a"},
				state: record.TaskRunning, place: stepPlace(1)},
			planTask{id: "z", steps: []string{"implementer"}, agents: []claim.Agent{"impl-z"}, needs: []string{"c"}, state: record.TaskWaiting})
		key, apply := f.issue.Key, applyFactsRaw(t, f.pool, f.engine)
		result := apply("c-fails-a", mmReport(t, f, "c", claim.RoleTester, "test-c", "head-c", "c-fails-a", "fail", 0, "a"))
		t.Logf("C's tester's fail naming A: %s", mmAnswer(result))
		if c := mmAgree(t, f.pool, f.engine, key, "c", "after C's tester's fail naming A"); c.StepWait != record.StepWaitAttestation {
			t.Fatalf("setup: C = state %s, wait %q; want it waiting for its attestation", c.State, c.StepWait)
		}
		mmPassA(t, f, apply, "head-a", "head-a2", "a-again")
		if c := mmAgree(t, f.pool, f.engine, key, "c", "after A passed again (the waiting branch joins C again)"); c.StepWait != record.StepWaitJoin {
			t.Errorf("C after A passed again = state %s, place %+v, wait %q; want it joined again: the route was not driven", c.State, c.Place, c.StepWait)
		}
	})
	t.Run("after a maintainer's request for changes", func(t *testing.T) {
		t.Parallel()
		mmRejoinedReviewer(t)
	})
}

// Approval-after-rejoin's unreported clause (the core's settleAttestations: a reviewer's row that
// holds only the completion a rejoin kept holds no report on this join, so the task is joined
// again whatever a person decided). C is joined again at its reviewer (mmRejoinedReviewer). A
// maintainer requests changes again during that join, which returns A and puts C in its attestation
// wait over its join wait, then approves C's head (held while C waits). A's pass a third time at
// head-a joins C again on the unreported row alone. C's join then ends, its reviewer reports on the
// new join and the held approval passes C.
func TestJoinAttemptMismatchUnreportedClause(t *testing.T) {
	t.Parallel()
	r := mmRejoinedReviewer(t)
	f, apply, key := r.f, r.apply, r.f.issue.Key
	mustTake(t, "the second request for changes", apply("review-2", mmReview(f, "c", 2, "head-c", "changes_requested", "Again.")))
	mmAgree(t, f.pool, f.engine, key, "c", "after the second request for changes")
	held := apply("review-3", mmReview(f, "c", 3, "head-c", "approved", "Looks good."))
	t.Logf("the approval while C waits: %s", mmAnswer(held))
	mid := mmAgree(t, f.pool, f.engine, key, "c", "after the held approval")
	mmPassA(t, f, apply, "head-a", "head-a", "a-third")
	if c := mmAgree(t, f.pool, f.engine, key, "c", "after A passed a third time (the unreported clause joins C again)"); c.StepWait != record.StepWaitJoin ||
		c.JoinAttempt <= mid.JoinAttempt {
		t.Errorf("C after A passed a third time = state %s, place %+v, wait %q, attempt %d; want it joined again after attempt %d: the route was not driven",
			c.State, c.Place, c.StepWait, c.JoinAttempt, mid.JoinAttempt)
	}
	joinEnds(t, f.pool, f.engine, key, "c")
	mmAgree(t, f.pool, f.engine, key, "c", "after C's join ends")
	deliverStart(t, f.pool, key, "c", claim.RoleReviewer)
	result := apply("c-review-new-join", mmReport(t, f, "c", claim.RoleReviewer, "rev-c", "head-c", "c-review-new-join", "", 0))
	t.Logf("C's reviewer's report on the new join: %s", mmAnswer(result))
	mmAgree(t, f.pool, f.engine, key, "c", "after C's reviewer's report on the new join")
}

// The first join, its requeue and the rejoin after it. X needs A, reviews it and waits; its first
// start (startReady) moves it to its reviewer waiting for its first join (the engine's moveTask,
// record.Store.WaitForJoin). D's request for changes sends A back and A's pass at head-a2 changes
// A's passed head while X waits: the settle leaves a waiting task as it is. The end of X's first
// join, read at head-a, is stale: the engine joins X again (requeueJoin). The end of the second join
// starts X's reviewer. Then a maintainer requests changes on X's pull request, which sends A back
// again and puts X in its attestation wait, X's reviewer reports, and A's pass at head-a3 joins X
// again (the waiting branch, after the first join).
func TestJoinAttemptMismatchFirstJoin(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "d", steps: []string{"reviewer"}, agents: []claim.Agent{"rev-d"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "x", steps: []string{"reviewer", "acceptance:owner"}, agents: []claim.Agent{"rev-x", "owner"}, needs: []string{"a"}, state: record.TaskWaiting})
	key, apply := f.issue.Key, applyFactsRaw(t, f.pool, f.engine)
	onStored(t, f.pool, f.engine, key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		stored, err := f.engine.store.Plan(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return err
		}
		return f.engine.startReady(ctx, tx, issue, stored, "", "")
	})
	first := mmAgree(t, f.pool, f.engine, key, "x", "after X's first start")
	if first.StepWait != record.StepWaitJoin {
		t.Fatalf("setup: X = state %s, place %+v, wait %q; want it waiting for its first join", first.State, first.Place, first.StepWait)
	}
	mmFailA(t, f, apply, 11)
	mmAgree(t, f.pool, f.engine, key, "x", "after D's request for changes sends A back")
	mmPassA(t, f, apply, "head-a", "head-a2", "a-again")
	mmAgree(t, f.pool, f.engine, key, "x", "after A passed again at head-a2 (X still waits for its first join)")
	stale := intake.TaskJoined{Issue: key, Generation: f.issue.Generation, Task: "x", Branch: first.BranchOf(key), Needs: first.Needs,
		Attempt: first.JoinAttempt, Head: "head-x", Inputs: map[string]string{"a": "head-a"}, SourceHeads: map[string]string{"a": "head-a"}}
	result := apply("x-joined-stale", stale)
	t.Logf("the end of X's first join, read at head-a: %s", mmAnswer(result))
	requeued := mmAgree(t, f.pool, f.engine, key, "x", "after the stale end of X's first join (the engine joins X again)")
	joinEnds(t, f.pool, f.engine, key, "x")
	running := mmAgree(t, f.pool, f.engine, key, "x", "after the end of X's current join")
	if running.StepWait != record.StepWaitNone {
		t.Fatalf("setup: X after its join = state %s, place %+v, wait %q (attempt %d, was %d); want its reviewer running", running.State, running.Place,
			running.StepWait, running.JoinAttempt, requeued.JoinAttempt)
	}
	result = apply("review-x-21", mmReview(f, "x", 21, "", "changes_requested", "A fails again."))
	t.Logf("a maintainer's request for changes on X's pull request: %s", mmAnswer(result))
	mmAgree(t, f.pool, f.engine, key, "x", "after the request for changes on X")
	if a := tasksOf(t, f.pool, f.engine, key)["a"]; a.State != record.TaskRunning {
		t.Fatalf("setup: A after the request for changes on X = state %s, place %+v; want it back at its implementation", a.State, a.Place)
	}
	mustTake(t, "X's reviewer's report", apply("x-review", mmReport(t, f, "x", claim.RoleReviewer, "rev-x", "head-x", "x-review", "", 0)))
	mmAgree(t, f.pool, f.engine, key, "x", "after X's reviewer's report")
	mmPassA(t, f, apply, "head-a2", "head-a3", "a-third")
	if x := mmAgree(t, f.pool, f.engine, key, "x", "after A passed at head-a3 (the settle joins X again)"); x.StepWait != record.StepWaitJoin ||
		x.JoinAttempt <= running.JoinAttempt {
		t.Errorf("X after A passed at head-a3 = state %s, place %+v, wait %q, attempt %d; want it joined again after attempt %d: the route was not driven",
			x.State, x.Place, x.StepWait, x.JoinAttempt, running.JoinAttempt)
	}
}

// The re-admission carry (the core settle's joinCarried): d needs c and waits for its join at its
// first step, the row of that join not run. The re-admission carries the run to generation 2, d's
// wait among it, and the settle queues d's join again at generation 2, at the attempt the wait
// carries. The end of the join of generation 2 starts d's step.
func TestJoinAttemptMismatchReadmissionCarry(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"test-c"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "d", steps: []string{"implementer"}, agents: []claim.Agent{"impl-d"}, needs: []string{"c"}, state: record.TaskRunning, place: stepPlace(1)})
	branch := "legion/" + root.Key + ".d"
	seedTaskBranch(t, pool, root.Key, "d", branch)
	attempt := joinWaits(t, pool, root.Key, root.Generation, "d")
	seedRecord(t, pool, func(tx pgx.Tx) error {
		row, err := record.NewOutboxRow(root.Key, record.TaskBranch{Generation: root.Generation, Task: "d", Attempt: attempt}, stepClock)
		if err != nil {
			return err
		}
		return record.NewStore().Enqueue(t.Context(), tx, row)
	})
	mmAgree(t, pool, engine, root.Key, "d", "before the re-admission")
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		next := root
		next.Generation++
		if err := recordtest.WriteIssue(ctx, tx, engine.store, next); err != nil {
			return err
		}
		return engine.store.CarryPlan(ctx, tx, root.Key, root.Generation, next.Generation, true)
	})
	if d := mmAgree(t, pool, engine, root.Key, "d", "after the re-admission (the settle queues the carried join)"); d.StepWait != record.StepWaitJoin {
		t.Fatalf("setup: d after the re-admission = state %s, place %+v, wait %q; want it waiting for its join", d.State, d.Place, d.StepWait)
	}
	joinFactSpent(t, "the end of d's join at generation 2", applyFactsRaw(t, pool, engine)("task-joined:2",
		intake.TaskJoined{Issue: root.Key, Generation: root.Generation + 1, Task: "d", Branch: branch, Needs: []string{"c"}, Attempt: attempt}))
	mmAgree(t, pool, engine, root.Key, "d", "after the end of d's join at generation 2")
}
