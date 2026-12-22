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

// Both reviewers share a role name, so reading the issue's first task instead of the
// completion's task can send back the wrong work.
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
	bHeld := bReviewing
	bHeld.state = record.TaskHeld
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
				before := keptOf(t, pool, engine, back.Task)
				if result := applyFacts(t, pool, engine)("move-b-with-a-entry", back); !result.Unspent ||
					result.Refusal == nil || result.Refusal.Status != 409 || result.Refusal.Code != "BACKWARD_STALE_ENTRY" {
					t.Fatalf("moving b with a's entry = %+v (refusal %+v), want it refused as stale and unspent", result, result.Refusal)
				}
				if after := keptOf(t, pool, engine, back.Task); !reflect.DeepEqual(after, before) {
					t.Fatalf("refusing the move changed b: before %+v, after %+v", before, after)
				}
				seedRecord(t, pool, func(tx pgx.Tx) error {
					var err error
					back.Entry, err = engine.store.OpenStep(t.Context(), tx, back.Issue, back.Generation, back.Task)
					return err
				})
				if back.Entry.Place.Task != back.Task {
					t.Fatalf("the open step for b = %+v, want b's own entry", back.Entry)
				}
				return back
			}, state: record.TaskRunning, place: stepPlace(1)},
		{name: "a sign-off", at: phase.Testing, a: aTesting, b: bAccepting,
			fact: func(t *testing.T, pool *pgxpool.Pool, engine *Engine) intake.Fact {
				signOff := rootsSignOff(t, pool, engine, "LEGION-208")
				signOff.Task = "b"
				return signOff
			}, state: record.TaskRunning, place: stepPlace(3)},
		{name: "a retry", at: phase.Testing, a: aTesting, b: bHeld,
			fact:  given(intake.RetryOrEscalate{Issue: "LEGION-208", Decision: intake.RetryDecision, Task: "b", Reason: "try b again"}),
			state: record.TaskRunning, place: stepPlace(2)},
		{name: "an escalation", at: phase.Testing, a: aTesting, b: bHeld,
			fact:  given(intake.RetryOrEscalate{Issue: "LEGION-208", Decision: intake.EscalateDecision, Task: "b", Reason: "b keeps failing"}),
			state: record.TaskHeld, place: stepPlace(2)},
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
			fact: func(*testing.T, *pgxpool.Pool, *Engine) intake.Fact {
				return intake.RestartPhase{Issue: "LEGION-208", Role: claim.RoleReviewer}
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
			fact:  given(intake.Push{Repo: repo, Branch: branch, Before: "head-b", After: "head-b2", Sender: "a-writer"}),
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
		{name: "a count of the reviews requested", at: phase.Reviewing, a: aReviewing, b: bReviewing,
			fact:  given(intake.PullRequestReviewRequests{Repo: repo, Number: 45, HeadSHA: "head-b"}),
			state: record.TaskRunning, place: stepPlace(2)},
		{name: "GitHub's draft flag", at: phase.Reviewing, a: aTesting, b: bReviewing,
			fact:  given(intake.PullRequestDraft{Repo: repo, Number: 45, HeadSHA: "head-b", Draft: true, UpdatedAt: at}),
			state: record.TaskRunning, place: stepPlace(2)},
		{name: "a reviewer completion", at: phase.Reviewing, a: aReviewing, b: bReviewing,
			fact: func(t *testing.T, pool *pgxpool.Pool, engine *Engine) intake.Fact {
				const key = "LEGION-208"
				issue := issueOf(t, pool, engine, key)
				run := seedRunAt(t, pool, key, issue.Generation, stepPlace(2).StepPlace("b"),
					agentClaim(t, key, "reviewer-2"), record.RunEntry{Entry: 1, Task: "Review task b."}, stepClock, true)
				return reviewCompletionOfRun(key, run, "head-b", "fail")
			}, state: record.TaskRunning, place: stepPlace(1)},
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
			if _, refresh := fact.(intake.PullRequestReviewRequests); refresh {
				if row := taskRoleRow(t, pool, engine, root.Key, "b", claim.RoleReviewer); row.Decision != nil || row.Completed() {
					t.Fatalf("a review-request refresh wrote a decision or a completion for b: %+v", row)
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

// An owner's retry that names a task of an issue whose run has no plan rows, an issue at
// admitted, is refused 409 TASK_NOT_AT_PHASE (intake.TaskOfNoPlan) and changes nothing: such a run
// holds no task (heldScope).
func TestARetryNamingATaskOfARunWithNoPlanRowsIsRefused(t *testing.T) {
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

	result := applyFacts(t, pool, engine)("retry-a", intake.RetryOrEscalate{Issue: root.Key, Decision: intake.RetryDecision, Task: "a", Reason: "try a again"})
	if want := intake.TaskOfNoPlan(root.Key, "a"); !reflect.DeepEqual(result.Refusal, want) {
		t.Fatalf("the retry naming a = %+v, want %+v", result.Refusal, want)
	}
	if after := standingOf(t, pool, engine, root.Key, false); !reflect.DeepEqual(after, before) {
		t.Fatalf("the refused retry changed %s:\n before %+v\n after  %+v", root.Key, before, after)
	}
}
