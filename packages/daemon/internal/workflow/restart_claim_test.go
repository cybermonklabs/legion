package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A restart of a phase asked for one claim (api's restartWorkedPhase) names that claim's token
// whole, the role's own included, and the workflow holds it to the claim the record names on the
// role's step when the fact applies (stepMovedRefusal): the start the restart queues hands the
// step's entry to that claim, so a step entered for another claim since the caller read it is
// refused with nothing changed — the issue stays where it stood and no start is queued. That holds
// for the operator's restart of an issue standing in its phase (intake.RestartPhase) and for the
// retry of one held from it (intake.RetryOrEscalate), and for the tester's own claim, whose step
// key a's agent works now. The control of each is the same fact naming the claim the step is: the
// phase is restarted. A retry naming no claim, the architect's own, is never held to one. A retry
// naming a claim of an issue whose task stopped before its first step, at admitted with no hold
// since a stop holds nothing, has no held phase to retry: it changes nothing and reads no claim.
func TestARestartNamingAClaimRestartsNoStepAnotherClaimWorks(t *testing.T) {
	t.Parallel()
	keyed := wakeTokenOf(t, entryIssue, claim.RoleImplementer)
	other := wakeTokenOf(t, entryIssue, claim.RoleReviewer)
	own := wakeTokenOf(t, entryIssue, claim.RoleTester)
	for _, tc := range []struct {
		name  string
		held  bool
		fact  intake.Fact
		moved claim.Token
	}{
		{name: "a restart of the claim on the step", fact: intake.RestartPhase{Issue: entryIssue, Role: claim.RoleTester, Claim: keyed}},
		{name: "a restart of a claim the step is no longer", fact: intake.RestartPhase{Issue: entryIssue, Role: claim.RoleTester, Claim: other}, moved: other},
		{name: "a restart of the role's own claim, whose step is a keyed agent's", fact: intake.RestartPhase{Issue: entryIssue, Role: claim.RoleTester, Claim: own}, moved: own},
		{name: "a retry of the held phase for the claim on the step", held: true,
			fact: intake.RetryOrEscalate{Issue: entryIssue, Decision: intake.RetryDecision, Claim: keyed}},
		{name: "a retry of the held phase for a claim the step is no longer", held: true,
			fact: intake.RetryOrEscalate{Issue: entryIssue, Decision: intake.RetryDecision, Claim: other}, moved: other},
		{name: "a retry of the held phase for the role's own claim, whose step is a keyed agent's", held: true,
			fact: intake.RetryOrEscalate{Issue: entryIssue, Decision: intake.RetryDecision, Claim: own}, moved: own},
		{name: "the architect's retry, which names no claim", held: true,
			fact: intake.RetryOrEscalate{Issue: entryIssue, Decision: intake.RetryDecision}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			issue := record.Issue{Key: entryIssue, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: entryIssue,
				Project: "LEGION", Title: "root", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U", HandedOver: true}
			if tc.held {
				issue.Phase, issue.Hold = phase.Held, &record.Hold{From: phase.Testing}
			}
			seedIssue(t, pool, issue)
			seedStepsPlan(t, pool, issue.Key, issue.Generation, "implementer:a", "tester:a")
			seedAt(t, pool, issue, issue.Phase)
			seedTreeLifecycle(t, pool, entryIssue)
			seedPhase(t, pool, record.PhaseRow{Issue: entryIssue, Role: claim.RoleTester, Claim: keyed, StepTask: "a", StepPlace: 2, Entry: seededEntry})
			seedRunAt(t, pool, issue.Key, issue.Generation, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 2},
				keyed, record.RunEntry{Entry: seededEntry}, stepClock, true)
			engine := testEngine(config.DesignGateRootIssues, nil)

			result := applyFacts(t, pool, engine)("restart", tc.fact)
			starts := superviseRowsOf(t, pool, entryIssue, "start")
			if tc.moved == "" {
				if result.Refusal != nil || len(starts) != 1 || starts[0].Role != claim.RoleTester {
					t.Fatalf("the restart = %+v queuing %+v, want it applied with the tester's one start", result.Refusal, starts)
				}
				assertPhase(t, pool, phase.Testing)
				return
			}
			if result.Refusal == nil || result.Refusal.Code != "PHASE_NOT_RESTARTED" {
				t.Fatalf("the restart for %s = %+v, want PHASE_NOT_RESTARTED: the step is %s's", tc.moved, result.Refusal, keyed)
			}
			if len(starts) != 0 {
				t.Fatalf("the refused restart queued %+v, want nothing", starts)
			}
			if tc.held {
				assertPhase(t, pool, phase.Held)
			} else {
				assertPhase(t, pool, phase.Testing)
			}
		})
	}

	t.Run("a retry naming a claim of an issue whose task stopped before its first step", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
		if result := applyFacts(t, pool, engine)("stop", ownersStop(t, root, "a")); result.Refusal != nil {
			t.Fatalf("the owner's stop was refused: %+v", result.Refusal)
		}
		result := applyFacts(t, pool, engine)("retry", intake.RetryOrEscalate{Issue: root.Key, Decision: intake.RetryDecision, Claim: keyed})
		if result.Refusal != nil {
			t.Fatalf("the retry = %+v, want it taken changing nothing: no held phase to retry, and no claim read", result.Refusal)
		}
		if starts := superviseRowsOf(t, pool, root.Key, "start"); len(starts) != 0 {
			t.Fatalf("the retry queued %+v, want nothing: no step runs at admitted", starts)
		}
		if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Admitted || issue.Hold != nil {
			t.Fatalf("%s stands in %s (hold %+v), want admitted with no hold, its task stopped", root.Key, issue.Phase, issue.Hold)
		}
	})
}
