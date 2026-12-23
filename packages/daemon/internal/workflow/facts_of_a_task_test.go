package workflow

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// taskKept is what a fact addressed to another task must leave of a task: its state, its place,
// its counts (record.ReturnCounts) and the entry of its exact task/place's stored run
// (record.Store.LatestRun, record.RunEntry.Entry).
type taskKept struct {
	state  record.TaskState
	place  record.TaskPlace
	counts record.ReturnCounts
	entry  int64
}

// keptOf is what task of the seeded issue's plan holds now, including the entry of its own stored
// run at its current place.
func keptOf(t *testing.T, pool *pgxpool.Pool, engine *Engine, task string) taskKept {
	t.Helper()
	row, ok := tasksOf(t, pool, engine, "LEGION-208")[task]
	if !ok {
		t.Fatalf("the plan of LEGION-208 holds no task %s", task)
	}
	var run record.Run
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		run, _, err = engine.store.LatestRun(t.Context(), tx, "LEGION-208", row.Place.StepPlace(task))
		return err
	})
	return taskKept{state: row.State, place: row.Place, counts: row.Counts, entry: run.Entry.Entry}
}

// roleAtPlace is the role of task's step at its place: the role its step names, without the step's
// agent key.
func roleAtPlace(task planTask) claim.Role {
	role, _, _ := strings.Cut(task.steps[task.place.Position-1], ":")
	return claim.Role(role)
}

// factOfB is one row of TestEveryFactOfATaskMovesOnlyThatTask: a kind of fact Engine.apply takes
// that names a task through a claim, a pull request or the owner. Tasks a and b run, each on its own
// branch with its own pull request (a's #44 at head-a on legion/LEGION-208.a, b's #45 at head-b on
// legion/LEGION-208.b), and c, which needs both, waits. The issue stands at at, the phase its tasks
// put it in. prepare, where given, moves the record further before the fact; fact is addressed to
// b; and b stands after it in state at place.
type factOfB struct {
	name    string
	at      phase.Phase
	a, b    planTask
	prepare func(t *testing.T, pool *pgxpool.Pool, engine *Engine)
	fact    func(t *testing.T, pool *pgxpool.Pool, engine *Engine) intake.Fact
	state   record.TaskState
	place   record.TaskPlace
}

// Every kind of fact that names a task - through the claim of its step's agent, through the
// pull request on its branch, or through its owner's call that names it - moves that task alone. In
// each row tasks a and b run, the fact is addressed to b, and a's place, state, counts and entry
// stand after it as they stood before it, while b stands where the fact leaves it. Each pull request
// fact names b's pull request #45 by its number or its branch. The rows are each kind of
// Engine.apply that names a task so: a completion, a phase worker's and the owner's move back, a
// sign-off, the operator's retry of a claim, a failed claim, the end of a join, a stop, and each
// fact of a pull request.
//
// The fault it catches is a handler that reads the issue's own standing, the phase its tasks derive,
// rather than the task its fact names (its control: the review's handler reads the task that stands
// where the issue stands, a, so the review row's request for changes on b's pull request returns a
// to its implementer).
func TestEveryFactOfATaskMovesOnlyThatTask(t *testing.T) {
	t.Parallel()
	running := func(id string, steps []string, agents []claim.Agent, at int) planTask {
		return planTask{id: id, steps: steps, agents: agents, state: record.TaskRunning, place: stepPlace(at)}
	}
	aImplementing := running("a", []string{"implementer", "reviewer"}, []claim.Agent{"implementer", "reviewer"}, 1)
	aTesting := running("a", []string{"implementer", "tester"}, []claim.Agent{"implementer", "tester"}, 2)
	aReviewing := running("a", []string{"implementer", "reviewer"}, []claim.Agent{"implementer", "reviewer"}, 2)
	bImplementing := running("b", []string{"implementer", "reviewer"}, []claim.Agent{"implementer-2", "reviewer-2"}, 1)
	bReviewing := running("b", []string{"implementer", "reviewer"}, []claim.Agent{"implementer-2", "reviewer-2"}, 2)
	bAccepting := running("b", []string{"implementer", "acceptance:owner", "reviewer"}, []claim.Agent{"implementer-2", "", "reviewer-2"}, 2)
	at := time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)
	const repo, branch = "sjawhar/legion", "legion/LEGION-208.b"
	given := func(fact intake.Fact) func(*testing.T, *pgxpool.Pool, *Engine) intake.Fact {
		return func(*testing.T, *pgxpool.Pool, *Engine) intake.Fact { return fact }
	}
	for _, row := range []factOfB{
		{name: "a completion", at: phase.Implementing, a: aTesting, b: bImplementing,
			fact: func(t *testing.T, _ *pgxpool.Pool, _ *Engine) intake.Fact {
				return completedBy(t, "LEGION-208", claim.RoleImplementer, "implementer-2", "b", "")
			}, state: record.TaskRunning, place: stepPlace(2)},
		{name: "a phase worker's move back", at: phase.Reviewing, a: aTesting, b: bReviewing,
			fact: func(t *testing.T, _ *pgxpool.Pool, _ *Engine) intake.Fact {
				return intake.BackwardMove{Issue: "LEGION-208", Requester: claim.RoleReviewer, To: phase.Implementing, Reason: "the change misses a case",
					By: agentClaim(t, "LEGION-208", "reviewer-2"), Generation: 1, Task: "b"}
			}, state: record.TaskRunning, place: stepPlace(1)},
		{name: "the owner's move back", at: phase.Testing, a: aTesting, b: bAccepting,
			fact: func(t *testing.T, pool *pgxpool.Pool, engine *Engine) intake.Fact {
				back := rootsMoveBack(t, pool, engine, "LEGION-208", phase.Implementing, "the evidence does not cover the migration")
				back.Task = "b"
				return back
			}, state: record.TaskRunning, place: stepPlace(1)},
		{name: "a sign-off", at: phase.Testing, a: aTesting, b: bAccepting,
			fact: func(t *testing.T, pool *pgxpool.Pool, engine *Engine) intake.Fact {
				signOff := rootsSignOff(t, pool, engine, "LEGION-208")
				signOff.Task = "b"
				return signOff
			}, state: record.TaskRunning, place: stepPlace(3)},
		{name: "a retry when both tasks run the same role", at: phase.Reviewing, a: aReviewing, b: bReviewing,
			prepare: func(t *testing.T, pool *pgxpool.Pool, _ *Engine) {
				for _, row := range []struct {
					task  string
					agent claim.Agent
					entry int64
				}{{"a", "reviewer", 5}, {"b", "reviewer-2", 3}} {
					seedRunAt(t, pool, "LEGION-208", 1, stepPlace(2).StepPlace(row.task), agentClaim(t, "LEGION-208", row.agent),
						record.RunEntry{Entry: row.entry}, stepClock, true)
				}
			},
			fact: func(t *testing.T, _ *pgxpool.Pool, _ *Engine) intake.Fact {
				return intake.RestartPhase{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: agentClaim(t, "LEGION-208", "reviewer-2")}
			}, state: record.TaskRunning, place: stepPlace(2)},
		{name: "a failed claim", at: phase.Implementing, a: aTesting, b: bImplementing,
			prepare: func(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
				taskMoves(t, pool, engine, "LEGION-208", "b", TriggerImplementationReady, "")
			},
			// b's reviewer step runs on the claim of its agent, reviewer-2 (record.StepRunClaim),
			// so the failure names that claim (Engine.claimFailed's claimWorksOn). worker_lost owes
			// b's entry again and leaves b running at its review, without a hold.
			fact: func(t *testing.T, _ *pgxpool.Pool, _ *Engine) intake.Fact {
				failed := failedClaim("LEGION-208", claim.RoleReviewer)
				failed.Claim = agentClaim(t, "LEGION-208", "reviewer-2")
				return failed
			}, state: record.TaskRunning, place: stepPlace(2)},
		{name: "the operator's restart of a claim", at: phase.Implementing, a: aTesting, b: bImplementing,
			prepare: func(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
				taskMoves(t, pool, engine, "LEGION-208", "b", TriggerImplementationReady, "")
			},
			fact: func(t *testing.T, _ *pgxpool.Pool, _ *Engine) intake.Fact {
				return intake.RestartPhase{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: agentClaim(t, "LEGION-208", "reviewer-2")}
			}, state: record.TaskRunning, place: stepPlace(2)},
		// Both tasks implement, so the issue's first matching task in task-id order is a.
		{name: "the end of a join", at: phase.Implementing, a: aImplementing, b: bImplementing,
			prepare: func(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
				const key = "LEGION-208"
				seedSlot(t, pool, record.Slot{Issue: key, Index: 0})
				// Mark the wait before an issueOf read boots the fixture and opens b's run.
				joinWaits(t, pool, key, 1, "b")
				assertWaits(t, tasksOf(t, pool, engine, key), "b", stepPlace(1), record.StepWaitJoin)
				assertNothingStarted(t, pool, key, "b", stepPlace(1))
			},
			fact: func(t *testing.T, pool *pgxpool.Pool, engine *Engine) intake.Fact {
				root := issueOf(t, pool, engine, "LEGION-208")
				task := tasksOf(t, pool, engine, root.Key)["b"]
				return intake.TaskJoined{Issue: root.Key, Generation: root.Generation, Task: "b", Branch: branch,
					Needs: task.Needs, Attempt: task.JoinAttempt}
			}, state: record.TaskRunning, place: stepPlace(1)},
		{name: "a stop", at: phase.Reviewing, a: aTesting, b: bReviewing,
			fact: func(t *testing.T, pool *pgxpool.Pool, engine *Engine) intake.Fact {
				return ownersStop(t, issueOf(t, pool, engine, "LEGION-208"), "b")
			}, state: record.TaskStopped, place: stepPlace(2)},
		{name: "the opening of a pull request", at: phase.Reviewing, a: aTesting, b: bReviewing,
			fact:  given(intake.PullRequestOpened{Repo: repo, Number: 47, Branch: branch, HeadSHA: "head-b2", Base: "main", UpdatedAt: at}),
			state: record.TaskRunning, place: stepPlace(2)},
		{name: "a synchronize", at: phase.Reviewing, a: aTesting, b: bReviewing,
			fact:  given(intake.PullRequestSynchronized{Repo: repo, Number: 45, Branch: branch, Before: "head-b", HeadSHA: "head-b2", UpdatedAt: at}),
			state: record.TaskRunning, place: stepPlace(2)},
		{name: "a push", at: phase.Reviewing, a: aTesting, b: bReviewing,
			fact:  given(intake.Push{Repo: repo, Branch: branch, Before: "head-b", After: "head-b2", Pusher: "a-writer", Sender: "a-writer"}),
			state: record.TaskRunning, place: stepPlace(2)},
		{name: "a CI settlement", at: phase.Reviewing, a: aTesting, b: bReviewing,
			fact: given(intake.PullRequestChecks{Repo: repo, Number: 45, HeadSHA: "head-b",
				CheckRuns: []record.AttemptRun{{Name: "build", ID: 1}, {Name: "unit", ID: 1}}, Generation: 1, Snapshot: "head-b-1", Failing: []string{"unit"}}),
			state: record.TaskRunning, place: stepPlace(2)},
		{name: "a read of the merge state", at: phase.Reviewing, a: aTesting, b: bReviewing,
			fact: given(intake.PullRequestMergeability{Repo: repo, Number: 45, HeadSHA: "head-b", Mergeable: record.MergeabilityMergeable,
				MergeState: record.MergeStateClean, ReadAt: at}),
			state: record.TaskRunning, place: stepPlace(2)},
		{name: "a read of the merge state that failed", at: phase.Reviewing, a: aTesting, b: bReviewing,
			fact:  given(intake.PullRequestMergeStateUnread{Repo: repo, Number: 45, HeadSHA: "head-b"}),
			state: record.TaskRunning, place: stepPlace(2)},
		{name: "a count of the reviews requested", at: phase.Reviewing, a: aTesting, b: bReviewing,
			fact:  given(intake.PullRequestReviewRequests{Repo: repo, Number: 45, HeadSHA: "head-b"}),
			state: record.TaskRunning, place: stepPlace(2)},
		{name: "GitHub's draft flag", at: phase.Reviewing, a: aTesting, b: bReviewing,
			fact:  given(intake.PullRequestDraft{Repo: repo, Number: 45, HeadSHA: "head-b", Draft: true, UpdatedAt: at}),
			state: record.TaskRunning, place: stepPlace(2)},
		{name: "a review", at: phase.Reviewing, a: aReviewing, b: bReviewing,
			fact: given(intake.PullRequestReview{Repo: repo, Number: 45, ID: 1, State: "changes_requested", CommitID: "head-b",
				Author: "a-writer", AuthorCanWrite: true, Body: "rename it", SubmittedAt: at}),
			state: record.TaskRunning, place: stepPlace(1)},
		{name: "the merge", at: phase.Reviewing, a: aTesting, b: bReviewing,
			fact:  given(intake.PullRequestMerged{Repo: repo, Number: 45, MergeSHA: "merge-b", HeadSHA: "head-b"}),
			state: record.TaskRunning, place: stepPlace(2)},
		{name: "the close", at: phase.Reviewing, a: aTesting, b: bReviewing,
			fact:  given(intake.PullRequestClosed{Repo: repo, Number: 45, HeadSHA: "head-b", UpdatedAt: at}),
			state: record.TaskRunning, place: stepPlace(2)},
		{name: "a removal from the merge queue", at: phase.Reviewing, a: aTesting, b: bReviewing,
			fact:  given(intake.PullRequestDequeued{Repo: repo, Number: 45, HeadSHA: "head-b"}),
			state: record.TaskRunning, place: stepPlace(2)},
		{name: "the end of a read of the merge queue", at: phase.Reviewing, a: aTesting, b: bReviewing,
			fact:  given(intake.MergeQueueReadDone{Issue: "LEGION-208", Number: 45, Head: "head-b"}),
			state: record.TaskRunning, place: stepPlace(2)},
		{name: "the end of a second read of a conflict", at: phase.Reviewing, a: aTesting, b: bReviewing,
			fact:  given(intake.ConflictConfirmDone{Issue: "LEGION-208", Number: 45, Head: "head-b", FirstReadAt: at}),
			state: record.TaskRunning, place: stepPlace(2)},
		{name: "a missing pull request", at: phase.Implementing, a: aTesting, b: bImplementing,
			fact:  given(intake.PullRequestMissing{Issue: "LEGION-208", Repo: repo, Branch: branch, HandoffCommit: "head-b"}),
			state: record.TaskRunning, place: stepPlace(1)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, row.at)
			seedTasks(t, pool, root.Key, root.Generation, row.a, row.b,
				planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-3"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
			for _, task := range []struct {
				id, head string
				number   int
			}{{"a", "head-a", 44}, {"b", "head-b", 45}} {
				own := "legion/LEGION-208." + task.id
				seedTaskBranch(t, pool, root.Key, task.id, own)
				seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: repo, Number: task.number,
					Branch: own, HeadSHA: task.head, Failing: []string{}})
			}
			if row.prepare != nil {
				row.prepare(t, pool, engine)
			}
			role := roleAtPlace(row.a)
			before := keptOf(t, pool, engine, "a")
			fact := row.fact(t, pool, engine)
			apply := applyFacts
			_, isJoin := fact.(intake.TaskJoined)
			retry, isRetry := fact.(intake.RestartPhase)
			var priorB taskKept
			if isRetry {
				priorB = keptOf(t, pool, engine, "b")
				if priorB.entry <= 0 {
					t.Fatalf("premise: retry of b has no entered reviewer step: %+v", priorB)
				}
			}
			if isJoin {
				// A join fact must end its own wait, without the fixture completing it.
				apply = applyFactsRaw
			}
			if result := apply(t, pool, engine)("fact-of-b", fact); result.Refusal != nil || result.Unspent {
				t.Fatalf("%s = %+v (refusal %+v), want it spent with no refusal", row.name, result, result.Refusal)
			}
			if after := keptOf(t, pool, engine, "a"); !reflect.DeepEqual(after, before) {
				t.Fatalf("after %s, which names b, a stands %+v, want %+v: a fact of b moves b alone", row.name, after, before)
			}
			tasks := tasksOf(t, pool, engine, root.Key)
			assertTask(t, tasks, "b", row.state, row.place)
			if isRetry {
				starts := startsOfTask(t, pool, root.Key, retry.Role, "b")
				if len(starts) != 1 || !starts[0].ResendEntry || starts[0].Entry != priorB.entry || startClaim(t, root.Key, starts[0]) != retry.Claim {
					t.Fatalf("the retry queued %+v, want one resend of b's entry %d on %s", starts, priorB.entry, retry.Claim)
				}
				if starts := startsOfTask(t, pool, root.Key, role, "a"); len(starts) != 0 {
					t.Fatalf("the retry queued starts for a: %+v", starts)
				}
			}
			if isJoin {
				assertWaits(t, tasks, "b", stepPlace(1), record.StepWaitNone)
				starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer)
				if len(starts) != 1 {
					t.Fatalf("after b's join the implementer's starts = %+v, want b's one start", starts)
				}
				start := starts[0]
				assertStartOf(t, start, "b")
				wantClaim := agentClaim(t, root.Key, "implementer-2")
				if start.PlanTask != "b" || start.Branch != branch || start.Claim != wantClaim {
					t.Fatalf("after b's join the start = %+v, want task b on %s for claim %s", start, branch, wantClaim)
				}
				countedStarts(t, pool, root.Key, "b", stepPlace(1))
				if starts := startsOfTask(t, pool, root.Key, role, "a"); len(starts) != 0 {
					t.Fatalf("after b's join a's %s starts = %+v, want none", role, starts)
				}
			}
		})
	}
}

// A restart fact that arrives after the issue no longer has a working step starts nothing, even
// when it names the worker the caller had selected. This issue is admitted without plan rows.
func TestARetryOfAnAdmittedIssueWithNoPlanRowsIsRefused(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedAt(t, pool, root, phase.Admitted)
	if stood := planStandingOf(t, pool, engine, root.Key, root.Generation); stood.plan != nil || stood.issue == nil || stood.issue.Phase != phase.Admitted {
		t.Fatalf("%s stands %+v with the plan %+v at generation %d, want it at admitted with no plan rows: the case's own premise",
			root.Key, stood.issue, stood.plan, root.Generation)
	}
	before := standingOf(t, pool, engine, root.Key, false)

	result := applyFacts(t, pool, engine)("retry", intake.RestartPhase{Issue: root.Key, Role: claim.RoleImplementer,
		Claim: agentClaim(t, root.Key, "implementer")})
	if result.Refusal == nil || result.Refusal.Status != 409 || result.Refusal.Code != "PHASE_NOT_RESTARTED" {
		t.Fatalf("the retry = %+v, want PHASE_NOT_RESTARTED", result.Refusal)
	}
	if after := standingOf(t, pool, engine, root.Key, false); !reflect.DeepEqual(after, before) {
		t.Fatalf("the refused retry changed %s:\n before %+v\n after  %+v", root.Key, before, after)
	}
}
