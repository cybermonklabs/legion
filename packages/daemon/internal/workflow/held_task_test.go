package workflow

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func failedClaimOf(t *testing.T, key string, role claim.Role, agent claim.Agent) intake.ClaimFailed {
	t.Helper()
	failed := failedClaim(key, role)
	named, err := record.SuperviseClaimNamed("legion", key, role, agentClaim(t, key, agent))
	if err != nil {
		t.Fatalf("the claim of %s on %s as the daemon names it: %v", agent, key, err)
	}
	failed.Claim = named
	return failed
}

func assertHeld(t *testing.T, tasks map[string]record.PlanTask, task string, place record.TaskPlace, reason record.HoldReason) {
	t.Helper()
	assertTask(t, tasks, task, record.TaskHeld, place)
	if got := tasks[task].HoldReason; got != reason {
		t.Fatalf("task %s is held for %q, want %q", task, got, reason)
	}
}

func assertRuns(t *testing.T, tasks map[string]record.PlanTask, task string, place record.TaskPlace) {
	t.Helper()
	assertTask(t, tasks, task, record.TaskRunning, place)
	if got := tasks[task].HoldReason; got != "" {
		t.Fatalf("task %s runs holding the reason %q, want none", task, got)
	}
}

func TestAFailedClaimsHoldReleasesItsTaskAndTheOtherGoesOn(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer-2", "reviewer-2"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		for _, task := range []string{"b", "a"} {
			if _, err := record.NewStore().AssignTaskBranch(t.Context(), tx, storedTaskID(t, tx, record.NewStore(), root.Key, root.Generation, task)); err != nil {
				return err
			}
		}
		return nil
	})
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 45,
		Branch: "legion/LEGION-208.b", HeadSHA: "head-b", Failing: []string{}})
	taskMoves(t, pool, engine, root.Key, "b", TriggerImplementationReady, "")
	apply := applyFacts(t, pool, engine)

	heldByFailure(t, pool, engine, root.Key, claim.RoleReviewer, failedClaimOf(t, root.Key, claim.RoleReviewer, "reviewer-2").Claim)

	tasks := tasksOf(t, pool, engine, root.Key)
	assertHeld(t, tasks, "b", stepPlace(2), "")
	assertRuns(t, tasks, "a", stepPlace(1))
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Implementing || issue.Hold != nil {
		t.Fatalf("%s with b held stands in %s (hold %+v), want implementing with no hold: a runs on", root.Key, issue.Phase, issue.Hold)
	}

	taskMoves(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")
	assertRuns(t, tasksOf(t, pool, engine, root.Key), "a", stepPlace(2))

	mustTake(t, "the operator's retry of b's reviewer", apply("retry-reviewer-2",
		intake.RetryOrEscalate{Issue: root.Key, Decision: intake.RetryDecision, Claim: agentClaim(t, root.Key, "reviewer-2"), Reason: "try b again"}))
	assertRuns(t, tasksOf(t, pool, engine, root.Key), "b", stepPlace(2))
	if retries := startsIn(t, pool, root.Key, claim.RoleReviewer, phase.Reviewing); !retriedBy(t, retries, root.Key, "reviewer-2", "45") {
		t.Fatalf("the reviewer's starts of %s in reviewing = %+v, want the retry's of b's agent reviewer-2, naming b's own pull request #45", root.Key, retries)
	}

	heldByFailure(t, pool, engine, root.Key, claim.RoleReviewer, failedClaimOf(t, root.Key, claim.RoleReviewer, "reviewer-2").Claim)
	assertHeld(t, tasksOf(t, pool, engine, root.Key), "b", stepPlace(2), "")
	mustTake(t, "the escalation of the one held task", apply("escalate", intake.RetryOrEscalate{Issue: root.Key,
		Decision: intake.EscalateDecision, To: intake.EscalationParent, RequestID: fixtureEscalationID,
		Parent: intake.EscalationCustody{Claim: fixtureDispatchParent}, Reason: "b keeps failing"}))
	assertHeld(t, tasksOf(t, pool, engine, root.Key), "b", stepPlace(2), record.HoldEscalated)
	held := noticesOfKind(t, pool, root.Key, "held")
	if last := held[len(held)-1]; last.Reason != string(record.HoldEscalated) || last.Escalation != "b keeps failing" || last.Summary != "task b, step 2" {
		t.Fatalf("the newest held notice of %s = %+v, want the escalation of task b, step 2, for %q", root.Key, last, "b keeps failing")
	}
	mustTake(t, "the retry of the one held task", apply("retry-the-held", intake.RetryOrEscalate{Issue: root.Key, Decision: intake.RetryDecision}))
	tasks = tasksOf(t, pool, engine, root.Key)
	assertRuns(t, tasks, "b", stepPlace(2))
	assertRuns(t, tasks, "a", stepPlace(2))

	heldByFailure(t, pool, engine, root.Key, claim.RoleReviewer, failedClaimOf(t, root.Key, claim.RoleReviewer, "reviewer").Claim)
	heldByFailure(t, pool, engine, root.Key, claim.RoleReviewer, failedClaimOf(t, root.Key, claim.RoleReviewer, "reviewer-2").Claim)
	tasks = tasksOf(t, pool, engine, root.Key)
	assertHeld(t, tasks, "a", stepPlace(2), "")
	assertHeld(t, tasks, "b", stepPlace(2), "")
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Held || issue.Hold == nil || issue.Hold.From != phase.Reviewing || issue.Hold.Reason != "" {
		t.Fatalf("%s with a and b held stands in %s (hold %+v), want held from reviewing: no task runs", root.Key, issue.Phase, issue.Hold)
	}

	const lastRetry = "try both again"
	mustTake(t, "the retry of held task a", apply("retry-a", intake.RetryOrEscalate{Issue: root.Key, Decision: intake.RetryDecision, Task: "a", Reason: lastRetry}))
	mustTake(t, "the retry of held task b", apply("retry-b", intake.RetryOrEscalate{Issue: root.Key, Decision: intake.RetryDecision, Task: "b", Reason: lastRetry}))
	tasks = tasksOf(t, pool, engine, root.Key)
	assertRuns(t, tasks, "a", stepPlace(2))
	assertRuns(t, tasks, "b", stepPlace(2))
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Reviewing || issue.Hold != nil {
		t.Fatalf("%s after the retry of each held task stands in %s (hold %+v), want reviewing with no hold", root.Key, issue.Phase, issue.Hold)
	}
	retries := slices.DeleteFunc(startsIn(t, pool, root.Key, claim.RoleReviewer, phase.Reviewing), func(start record.SuperviseRequest) bool {
		return !strings.Contains(start.Task, lastRetry)
	})
	if !retriedBy(t, retries, root.Key, "reviewer", "42") || !retriedBy(t, retries, root.Key, "reviewer-2", "45") {
		t.Fatalf("the reviewer's starts of %s in reviewing that carry the last retry's reason = %+v, want the retry of a's agent reviewer told #42 and of b's agent reviewer-2 told #45", root.Key, retries)
	}
}

func TestAFailedClaimsHoldOfThePlansOneTaskIsReleasedAndNamesIt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Reviewing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskRunning, place: stepPlace(2)})
	apply := applyFacts(t, pool, engine)

	heldByFailure(t, pool, engine, root.Key, claim.RoleReviewer, failedClaimOf(t, root.Key, claim.RoleReviewer, "reviewer").Claim)

	assertHeld(t, tasksOf(t, pool, engine, root.Key), "a", stepPlace(2), "")
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Held || issue.Hold == nil || issue.Hold.From != phase.Reviewing || issue.Hold.Reason != "" {
		t.Fatalf("%s with a held stands in %s (hold %+v), want held from reviewing: no task runs", root.Key, issue.Phase, issue.Hold)
	}

	mustTake(t, "the operator's retry of a's reviewer", apply("retry-reviewer",
		intake.RetryOrEscalate{Issue: root.Key, Decision: intake.RetryDecision, Claim: agentClaim(t, root.Key, "reviewer"), Reason: "try a again"}))
	assertRuns(t, tasksOf(t, pool, engine, root.Key), "a", stepPlace(2))
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Reviewing || issue.Hold != nil {
		t.Fatalf("%s after the retry of a stands in %s (hold %+v), want reviewing with no hold", root.Key, issue.Phase, issue.Hold)
	}
	if retries := startsIn(t, pool, root.Key, claim.RoleReviewer, phase.Reviewing); !retriedBy(t, retries, root.Key, "reviewer", "42") {
		t.Fatalf("the reviewer's starts of %s in reviewing = %+v, want the retry's of a's agent reviewer, naming the pull request #42", root.Key, retries)
	}

	heldByFailure(t, pool, engine, root.Key, claim.RoleReviewer, failedClaimOf(t, root.Key, claim.RoleReviewer, "reviewer").Claim)
	mustTake(t, "the escalation of a", apply("escalate-a", intake.RetryOrEscalate{Issue: root.Key,
		Decision: intake.EscalateDecision, To: intake.EscalationParent, RequestID: fixtureEscalationID,
		Parent: intake.EscalationCustody{Claim: fixtureDispatchParent}, Reason: "a keeps failing"}))
	assertHeld(t, tasksOf(t, pool, engine, root.Key), "a", stepPlace(2), record.HoldEscalated)
	held := noticesOfKind(t, pool, root.Key, "held")
	if len(held) != 1 || held[0].Phase != phase.Reviewing || held[0].Reason != string(record.HoldEscalated) || held[0].Escalation != "a keeps failing" ||
		held[0].Summary != "task a, step 2" {
		t.Fatalf("the held notices of %s = %+v, want one, the escalation from reviewing for %q, naming %q", root.Key, held, "a keeps failing", "task a, step 2")
	}

	mustTake(t, "the retry of the one held task", apply("retry-the-held", intake.RetryOrEscalate{Issue: root.Key, Decision: intake.RetryDecision}))
	assertRuns(t, tasksOf(t, pool, engine, root.Key), "a", stepPlace(2))
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Reviewing || issue.Hold != nil {
		t.Fatalf("%s after the retry of the one held task stands in %s (hold %+v), want reviewing with no hold", root.Key, issue.Phase, issue.Hold)
	}
}

func TestAVersionThatChangesTheTaskOfAnIssueHeldAtTheReleaseIsRefusedAsBefore(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Testing)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester", "reviewer")
	holdFrom(t, pool, root.Key, phase.Testing)
	apply := applyFacts(t, pool, engine)
	steps := taskOf(t, pool, engine, root.Key)

	result := apply("plan:LEGION-208:1:plan-artifact:3", laterVersion(t, root.Key, root.Generation, 3,
		givenTask(t, "Build the widget.", "implementer", "reviewer")))

	if want := runningRefusal(); !reflect.DeepEqual(result.Refusal, want) {
		t.Fatalf("a version that changes the steps of held task a = %+v, want %+v: a held task is changed only in its text", result.Refusal, want)
	}
	assertHeld(t, tasksOf(t, pool, engine, root.Key), "a", stepPlace(2), "")
	if task := taskOf(t, pool, engine, root.Key); task.PlanVersion != steps.PlanVersion {
		t.Fatalf("task a after the refused version is of version %d, want %d: the refusal writes nothing", task.PlanVersion, steps.PlanVersion)
	}

	mustTake(t, "the owner's retry", apply("retry", intake.RetryOrEscalate{Issue: root.Key, Decision: intake.RetryDecision}))

	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Testing || issue.Hold != nil {
		t.Fatalf("%s after the retry stands in %s (hold %+v), want testing with no hold", root.Key, issue.Phase, issue.Hold)
	}
	assertRuns(t, tasksOf(t, pool, engine, root.Key), "a", stepPlace(2))
	if starts := startsIn(t, pool, root.Key, claim.RoleTester, phase.Testing); len(starts) != 1 || !starts[0].ResendEntry {
		t.Fatalf("the tester's starts of %s in testing = %+v, want the retry's one", root.Key, starts)
	}
}

func heldReview(t *testing.T, pool *pgxpool.Pool, key string, generation uint64) {
	t.Helper()
	seedTasks(t, pool, key, generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer-2", "reviewer"}, state: record.TaskRunning, place: stepPlace(2)},
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		return records.HoldTask(t.Context(), tx, storedTaskID(t, tx, records, key, generation, "b"), "")
	})
	standAsRows(t, pool, key)
}

func TestAHeldTasksStepTakesNoWork(t *testing.T) {
	t.Parallel()
	t.Run("the ready of its worker is given no task", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
		heldReview(t, pool, root.Key, root.Generation)
		seedPhaseWorker(t, pool, root.Key, claim.RoleReviewer, "")
		if issue := issueOf(t, pool, engine, root.Key); !slices.ContainsFunc(issue.Running, func(step record.RunningStep) bool {
			return step.Task == "b" && step.Role == claim.RoleReviewer && step.Held
		}) {
			t.Fatalf("premise: the running steps of %s = %+v, want b's reviewer's step among them, held", root.Key, issue.Running)
		}

		if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "supervise", "supervise:reviewer:2:ready",
			intake.ClaimReady{Issue: root.Key, Role: claim.RoleReviewer, Launch: 2}, engine, admissionStub{}); err != nil {
			t.Fatalf("apply the reviewer's ready: %v", err)
		}

		if starts := roleStartsOf(t, pool, root.Key, claim.RoleReviewer); len(starts) != 0 {
			t.Fatalf("the ready of the reviewer queued the starts %+v, want none: b's step is held", starts)
		}
	})

	t.Run("a CI settlement wakes the running task's agent alone", func(t *testing.T) {
		rig := newWakeRigOn(t, func(pool *pgxpool.Pool) { heldReview(t, pool, "LEGION-208", wakeIssueGeneration) })
		seedReleasedClaim(t, rig.pool, claim.RoleReviewer, "session-reviewer")
		var woke []claim.Token
		if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			woke, err = rig.engine.wakeOnSettlement(ctx, tx, settlement("head1", "build"))
			return err
		}); err != nil {
			t.Fatalf("wake on the settlement: %v", err)
		}
		if want := []claim.Token{wakeToken(t, claim.RoleImplementer)}; !slices.Equal(woke, want) {
			t.Fatalf("the settlement woke %v, want %v: a's implementer, and not b's reviewer, whose step is held", woke, want)
		}
	})
}

func TestTheIssueHeldForAFailedClaimOfATaskIsDatedWhereItsWriteHoldsIt(t *testing.T) {
	t.Parallel()
	later := stepClock.Add(time.Hour)
	held := func(t *testing.T, pool *pgxpool.Pool, key, why string, want time.Time) record.Issue {
		t.Helper()
		issue := storedIssue(t, pool, key)
		if issue.Phase != phase.Held || issue.Hold == nil || issue.Hold.Since == nil || !issue.Hold.Since.Equal(want) {
			t.Fatalf("%s %s stands in %s with hold %+v, want held with its hold begun at %s", key, why, issue.Phase, issue.Hold, want.Format(time.RFC3339))
		}
		return issue
	}
	dated := func(t *testing.T, pool *pgxpool.Pool, key string) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(t.Context(), "select count(*) from issue_holds where issue = $1", key).Scan(&n); err != nil {
			t.Fatalf("count the hold times of %s: %v", key, err)
		}
		return n
	}
	cRuns := func(t *testing.T) (*pgxpool.Pool, *Engine, record.Issue) {
		t.Helper()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedRolesAToE(t, pool, root)
		firstStep(t, pool, engine, root.Key)
		taskMoves(t, pool, engine, root.Key, "b", TriggerTesterPassed, "")
		tasks := tasksOf(t, pool, engine, root.Key)
		assertRuns(t, tasks, "a", stepPlace(1))
		assertTask(t, tasks, "b", record.TaskDone, stepPlace(1))
		assertRuns(t, tasks, "c", stepPlace(1))
		return pool, engine, root
	}

	t.Run("a's move to done leaves the issue held for c's failed claim", func(t *testing.T) {
		pool, engine, root := cRuns(t)
		heldByFailure(t, pool, engine, root.Key, claim.RoleReviewer, "")
		tasks := tasksOf(t, pool, engine, root.Key)
		assertRuns(t, tasks, "a", stepPlace(1))
		assertHeld(t, tasks, "c", stepPlace(1), "")
		if issue := storedIssue(t, pool, root.Key); issue.Phase == phase.Held || issue.Hold != nil || dated(t, pool, root.Key) != 0 {
			t.Fatalf("%s after c's failed claim stands in %s with hold %+v and %d hold times, want it running where a runs, with no hold and no time",
				root.Key, issue.Phase, issue.Hold, dated(t, pool, root.Key))
		}

		clockReads(engine, later)
		taskMoves(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")

		tasks = tasksOf(t, pool, engine, root.Key)
		assertTask(t, tasks, "a", record.TaskDone, stepPlace(1))
		assertHeld(t, tasks, "c", stepPlace(1), "")
		issue := held(t, pool, root.Key, "after a's implementation passed", later)
		if issue.Hold.From != phase.Reviewing || issue.Hold.Reason != "" {
			t.Fatalf("%s after a's implementation passed is held %+v, want held from reviewing for c's failed claim", root.Key, issue.Hold)
		}
	})

	t.Run("c's failed claim leaves the issue held for a's stop", func(t *testing.T) {
		pool, engine, root := cRuns(t)
		mustTake(t, "the owner's stop of a", applyFacts(t, pool, engine)("stop-a", ownersStop(t, root, "a")))
		assertTask(t, tasksOf(t, pool, engine, root.Key), "a", record.TaskStopped, stepPlace(1))
		if issue := storedIssue(t, pool, root.Key); issue.Phase == phase.Held || issue.Hold != nil || dated(t, pool, root.Key) != 0 {
			t.Fatalf("%s after a's stop stands in %s with hold %+v and %d hold times, want it running where c runs, with no hold and no time",
				root.Key, issue.Phase, issue.Hold, dated(t, pool, root.Key))
		}

		clockReads(engine, later)
		heldByFailure(t, pool, engine, root.Key, claim.RoleReviewer, "")

		tasks := tasksOf(t, pool, engine, root.Key)
		assertTask(t, tasks, "a", record.TaskStopped, stepPlace(1))
		assertHeld(t, tasks, "c", stepPlace(1), "")
		held(t, pool, root.Key, "after c's failed claim", later)
	})

	t.Run("d's stop keeps the moment the failed claims' hold of the issue began", func(t *testing.T) {
		pool, engine, root := cRuns(t)
		apply := applyFacts(t, pool, engine)
		heldByFailure(t, pool, engine, root.Key, claim.RoleReviewer, "")
		clockReads(engine, later)
		heldByFailure(t, pool, engine, root.Key, claim.RoleImplementer, "")
		tasks := tasksOf(t, pool, engine, root.Key)
		assertHeld(t, tasks, "a", stepPlace(1), "")
		assertHeld(t, tasks, "c", stepPlace(1), "")
		assertTask(t, tasks, "d", record.TaskWaiting, record.TaskPlace{})
		held(t, pool, root.Key, "after a's failed claim, with c's held", later)
		var dAt phase.Phase
		var dHold *record.Hold
		onTask(t, pool, engine, root.Key, "d", func(_ context.Context, _ pgx.Tx, s TaskScope) error {
			dAt, dHold = s.standing()
			return nil
		})
		if dAt != phase.Admitted || dHold != nil {
			t.Fatalf("task d of %s stands in %s with hold %+v, want admitted with no hold", root.Key, dAt, dHold)
		}

		clockReads(engine, later.Add(time.Hour))
		mustTake(t, "the owner's stop of d", apply("stop-d", ownersStop(t, root, "d")))

		tasks = tasksOf(t, pool, engine, root.Key)
		assertHeld(t, tasks, "a", stepPlace(1), "")
		assertHeld(t, tasks, "c", stepPlace(1), "")
		assertTask(t, tasks, "d", record.TaskStopped, record.TaskPlace{})
		held(t, pool, root.Key, "after the owner's stop of d", later)
	})
}
