package workflow

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The tests here hold that a failed claim ends the open retro it works whatever else its failure holds: an
// architect's failure (the owner's retro), the close of a production check, and the loss of a phase step all still
// follow the retro's end. Where the retro's agent is not the one the close or the merge names in these fixtures, the
// test names it on the retro's row, as retroAgent names it in the plan the comment gives.

// failedAs is the failure fact the daemon writes for token (intake.ClaimFailedOf), which names role's own claim "".
func failedAs(token claim.Token, tree, issue string, role claim.Role, cause supervise.FailureCause) intake.ClaimFailed {
	return intake.ClaimFailedOf(supervise.Claim{Token: token, Project: "legion", Tree: tree, Issue: issue, Role: role,
		State: supervise.StateFailed, Failure: "the claim failed", FailureCause: cause}, supervise.Limits{LaunchFailures: 3, PromptFailures: 3, PromptRetires: 2})
}

// openTaskRetro opens the retro of task on issue's run, as giveRetroBesideMerge opens it, on agent.
func openTaskRetro(t *testing.T, pool *pgxpool.Pool, issue record.Issue, task string, agent claim.Token, at time.Time) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		st := record.NewStore()
		var runs int
		if err := tx.QueryRow(t.Context(), `select count(*) from run_retros where issue = $1 and generation = $2`, issue.Key, issue.Generation).
			Scan(&runs); err != nil {
			return err
		}
		if runs == 0 {
			if err := st.MarkRunStarted(t.Context(), tx, issue.Key, issue.Generation, issue.Tree, at, true); err != nil {
				return err
			}
		}
		return st.OpenTaskRetro(t.Context(), tx, record.TaskRetroKey{Issue: issue.Key, Generation: issue.Generation, Task: task}, issue.Tree, at, at, agent, 0)
	})
}

func taskRetroNow(t *testing.T, pool *pgxpool.Pool, issue record.Issue, task string) *record.RunRetro {
	t.Helper()
	var retro *record.RunRetro
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		retro, err = record.NewStore().RetroOfTask(t.Context(), tx, record.TaskRetroKey{Issue: issue.Key, Generation: issue.Generation, Task: task})
		return err
	})
	if retro == nil {
		t.Fatalf("UNKNOWN: %s run %d holds no retro of task %s", issue.Key, issue.Generation, task)
	}
	return retro
}

func endedByItsAgentsGoing(retro *record.RunRetro) bool {
	return !retro.Open() && retro.Outcome == record.RetroOutcomeStopped && retro.EndedBy == record.RetroEndAgentGone
}

// TestAnOwnersRetroAfterTheCloseEndsWhenTheOwnersClaimFails holds the end of the retro after the close that the owner
// runs (retroAgent names record.OwnerClaim when the merging task has no implementation step, as
// TestTheRetroAfterACloseKeepsItsMergingTasksOwnImplementer holds) by the failure of the owner's claim, an architect's,
// which the daemon names "". The workflow handles an architect's failure apart, and that handling returns for an issue
// out of the workflow, so the retro's end must come before it.
func TestAnOwnersRetroAfterTheCloseEndsWhenTheOwnersClaimFails(t *testing.T) {
	t.Parallel()
	r := newRetroRig(t)
	r.root(t, phase.Implementing)
	r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
	startRetroFixtureRun(t, r, "LEGION-209")
	r.person(t, "LEGION-209", "done")
	owner := treeRoleToken(t, "LEGION-209", claim.RoleArchitect)
	seedRecord(t, r.pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `update run_retros set agent = $1 where issue = 'LEGION-209' and generation = 3 and opened_at is not null`, owner)
		return err
	})
	if row, found := runRetroOf(t, r.pool, "LEGION-209", 3); !found || !row.open() || row.agent != owner {
		t.Fatalf("UNKNOWN: the run_retros row after the close = %+v (found %t), want the retro open on the owner's claim %s", row, found, owner)
	}
	failed := failedAs(claim.Token(owner), "LEGION-208", "LEGION-209", claim.RoleArchitect, supervise.CauseLaunchRefused)
	if failed.Claim != "" {
		t.Fatalf("UNKNOWN: the daemon's failure fact names the owner's own claim %q, want \"\": this test holds the name the daemon gives it", failed.Claim)
	}
	mustTake(t, "the failure of the owner's claim", r.apply("claim-failed:LEGION-209:architect", failed))
	if row, found := runRetroOf(t, r.pool, "LEGION-209", 3); !found || row.ended == nil || row.outcome != record.RetroOutcomeStopped ||
		row.endedBy != record.RetroEndAgentGone {
		t.Fatalf("the owner's retro after the close at the failure of the owner's claim = %+v (found %t), want it ended stopped by its agent's going", row, found)
	}
}

// TestAnOwnersRetroEndsOnceWhenTheOwnerFailsAtItsAcceptanceAndTheOwnerStartsAgain holds the order of the retro's end
// and the owner's restart for a root that runs: the owner's claim works the acceptance and an owner's retro beside the
// merge of a task with no implementation step. Its failure ends the retro, and the owner still starts again, once per
// failure, as TestARootsOwnArchitectThatFailsAtItsAcceptanceIsStartedAgain holds with no retro. A second failure ends
// the ended retro no more.
func TestAnOwnersRetroEndsOnceWhenTheOwnerFailsAtItsAcceptanceAndTheOwnerStartsAgain(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := acceptingRoot(t, pool)
	engine := stepEngine(nil)
	owner, err := record.OwnerClaim(root)
	if err != nil {
		t.Fatal(err)
	}
	openTaskRetro(t, pool, root, "a", owner, stepClock)
	if retro := taskRetroNow(t, pool, root, "a"); !retro.Open() || retro.Agent != owner {
		t.Fatalf("UNKNOWN: the retro of task a = %+v, want it open on the owner's claim %s", retro, owner)
	}
	failed := failedAs(owner, root.Tree, root.Key, claim.RoleArchitect, supervise.CauseLaunchRefused)
	if failed.Claim != "" {
		t.Fatalf("UNKNOWN: the daemon's failure fact names the owner's own claim %q, want \"\"", failed.Claim)
	}
	applyOwned(t, pool, engine, "root-owner-failed:1", failed)
	first := taskRetroNow(t, pool, root, "a")
	if !endedByItsAgentsGoing(first) {
		t.Fatalf("the owner's retro at the owner's failure = %+v, want it ended stopped by its agent's going", first)
	}
	starts := roleStartsOf(t, pool, root.Key, claim.RoleArchitect)
	if len(starts) != 1 || starts[0].Op != "start" || starts[0].Tree != root.Key || starts[0].Generation != root.Generation || starts[0].RetroRun != 0 {
		t.Fatalf("the owner's failure queued the architect starts %+v, want the one plain start of %s's architect: the owner starts again", starts, root.Key)
	}
	died := noticesOf(t, pool, root.Key, "worker-died")
	if len(died) != 1 || !strings.Contains(died[0].Reason, "the daemon starts it again now") {
		t.Fatalf("the owner's failure told the worker-died notices %+v, want one that says the daemon starts it again now", died)
	}
	execSQL(t, pool, `delete from outbox where issue = $1 and kind in ('supervise', 'notice', 'controller_notice')`, root.Key)
	applyOwned(t, pool, engine, "root-owner-failed:2", failed)
	second := taskRetroNow(t, pool, root, "a")
	if second.EndedAt == nil || first.EndedAt == nil || !second.EndedAt.Equal(*first.EndedAt) || !endedByItsAgentsGoing(second) {
		t.Fatalf("the owner's retro after a second failure = %+v, want it as the first failure ended it: %+v", second, first)
	}
	if starts := roleStartsOf(t, pool, root.Key, claim.RoleArchitect); len(starts) != 1 {
		t.Fatalf("the second failure queued the architect starts %+v, want one: the owner starts again at each failure", starts)
	}
}

// TestAFailedClaimThatWorksARetroAndAStepLosesTheStepToo holds that the end of a retro takes nothing else from the
// failure of its agent's claim. A retro beside the merge opens while the issue runs (giveRetroBesideMerge), on the
// merged task's implementer, and that claim can work another task's step: here the implementer's own claim works task
// a's implementation and the retro of task b, which merged. Its failure ends the retro and loses the step (WorkerLost
// and the worker-died notice), as the same failure with no retro open does.
func TestAFailedClaimThatWorksARetroAndAStepLosesTheStepToo(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		retro bool
	}{
		{name: "no retro open, the control"},
		{name: "the claim works the open retro of task b", retro: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Implementing)
			seedTasks(t, pool, root.Key, root.Generation,
				planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskDone, place: stepPlace(1)})
			implementer := agentClaim(t, root.Key, "implementer")
			seedRunAt(t, pool, root.Key, root.Generation, stepPlace(1).StepPlace("a"), implementer, record.RunEntry{Entry: 1}, stepClock, true)
			if tc.retro {
				openTaskRetro(t, pool, root, "b", implementer, stepClock)
			}
			failed := failedClaimOf(t, root.Key, claim.RoleImplementer, "implementer")
			if failed.Claim != "" {
				t.Fatalf("UNKNOWN: the failure of the implementer's own claim names %q, want \"\"", failed.Claim)
			}
			mustTake(t, "the failure of the implementer's own claim", applyFacts(t, pool, engine)("implementer-failed", failed))
			if tc.retro {
				if retro := taskRetroNow(t, pool, root, "b"); !endedByItsAgentsGoing(retro) {
					t.Fatalf("the retro of task b at its agent's failure = %+v, want it ended stopped by its agent's going", retro)
				}
			}
			died := noticesOfKind(t, pool, root.Key, "worker-died")
			if len(died) != 1 || died[0].Role != claim.RoleImplementer || died[0].Phase != phase.Implementing {
				t.Fatalf("the failure of the implementer's own claim (retro open %t) told the worker-died notices %+v, want one of the "+
					"implementer in implementing: the claim lost task a's step", tc.retro, died)
			}
		})
	}
}

// TestAFailedClaimThatServesACheckAndARetroEndsBoth holds that a claim that serves a production check look and works
// an open retro ends both when it fails: the check closes as not run, and the retro ends stopped by its agent's going.
// stopIssueAfterRetro reads a claim that serves a check and is the retro's agent, so the workflow keeps that state;
// here the retro is on the tester's claim, which serves look 1.
func TestAFailedClaimThatServesACheckAndARetroEndsBoth(t *testing.T) {
	t.Parallel()
	rig := childCheckRig(t)
	child := storedIssue(t, rig.pool, "LEGION-209")
	tester := agentClaim(t, child.Key, claim.Agent(claim.RoleTester))
	openTaskRetro(t, rig.pool, child, "default", tester, checkOpened)
	if check := productionCheck(t, rig.pool, child.Key); check == nil || !check.Open() || !check.LookOpen {
		t.Fatalf("UNKNOWN: the check before the failure = %+v, want look 1 open", check)
	}
	rig.apply("tester-failed", failedClaim(child.Key, claim.RoleTester))
	if check := productionCheck(t, rig.pool, child.Key); check.Open() || check.Outcome != record.CheckNotRun || check.LookOpen {
		t.Fatalf("the check after the tester's claim failed = %+v, want it closed as not run", check)
	}
	if retro := taskRetroNow(t, rig.pool, child, "default"); !endedByItsAgentsGoing(retro) {
		t.Fatalf("the retro on the tester's claim after its failure = %+v, want it ended stopped by its agent's going", retro)
	}
}

// TestAFailedClaimInTaskCustodyEndsItsRetroAndNothingElse holds the failure of a claim in task custody, which the
// daemon sends only to end the retro the claim works: the workflow ends the retro and queues no notice and loses no
// step, since the task observation handles the rest of that failure.
func TestAFailedClaimInTaskCustodyEndsItsRetroAndNothingElse(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskDone, place: stepPlace(1)})
	implementer := agentClaim(t, root.Key, "implementer")
	seedRunAt(t, pool, root.Key, root.Generation, stepPlace(1).StepPlace("a"), implementer, record.RunEntry{Entry: 1}, stepClock, true)
	openTaskRetro(t, pool, root, "b", implementer, stepClock)
	failed := failedClaimOf(t, root.Key, claim.RoleImplementer, "implementer")
	failed.TaskCustody = true
	mustTake(t, "the failure of the implementer's own claim in task custody", applyFacts(t, pool, engine)("implementer-failed", failed))
	if retro := taskRetroNow(t, pool, root, "b"); !endedByItsAgentsGoing(retro) {
		t.Fatalf("the retro of task b at its agent's failure in task custody = %+v, want it ended stopped by its agent's going", retro)
	}
	if died := noticesOfKind(t, pool, root.Key, "worker-died"); len(died) != 0 {
		t.Fatalf("the failure in task custody told the worker-died notices %+v, want none: the task observation tells of it", died)
	}
}
