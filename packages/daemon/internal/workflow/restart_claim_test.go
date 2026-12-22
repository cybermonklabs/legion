package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The operator's retry binds the exact claim, including the role's original claim, to the open
// run it reads. An old claim cannot restart the run that replaced it. A retry against admitted
// work cannot replace the gate and the ordinary first start.
func TestARestartNamingAClaimRestartsNoStepAnotherClaimWorks(t *testing.T) {
	t.Parallel()
	keyed := wakeTokenOf(t, entryIssue, claim.RoleImplementer)
	other := agentClaim(t, entryIssue, "tester-old")
	own := wakeTokenOf(t, entryIssue, claim.RoleTester)
	for _, tc := range []struct {
		name  string
		token claim.Token
	}{
		{name: "a restart of the claim on the step", token: keyed},
		{name: "a restart of a claim the step is no longer", token: other},
		{name: "a restart of the role's own claim, whose step is a keyed agent's", token: own},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			issue := record.Issue{Key: entryIssue, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: entryIssue,
				Project: "LEGION", Title: "root", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U", HandedOver: true}
			seedIssue(t, pool, issue)
			seedStepsPlan(t, pool, issue.Key, issue.Generation, "implementer:a", "tester:a")
			seedAt(t, pool, issue, issue.Phase)
			seedTreeLifecycle(t, pool, entryIssue)
			seedPhase(t, pool, record.PhaseRow{Issue: entryIssue, Role: claim.RoleTester, Claim: keyed, StepTask: "a", StepPlace: 2, Entry: seededEntry})
			seedRunAt(t, pool, issue.Key, issue.Generation, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 2},
				other, record.RunEntry{Entry: seededEntry - 1}, stepClock, false)
			seedRunAt(t, pool, issue.Key, issue.Generation, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 2},
				keyed, record.RunEntry{Entry: seededEntry}, stepClock, true)
			engine := testEngine(config.DesignGateRootIssues, nil)

			result := applyFacts(t, pool, engine)("restart", intake.RestartPhase{Issue: entryIssue, Role: claim.RoleTester, Claim: tc.token})
			starts := superviseRowsOf(t, pool, entryIssue, "start")
			if tc.token == keyed {
				if result.Refusal != nil || len(starts) != 1 || starts[0].Role != claim.RoleTester ||
					startClaim(t, entryIssue, starts[0]) != keyed || starts[0].Entry != seededEntry || !starts[0].ResendEntry {
					t.Fatalf("the restart = %+v queuing %+v, want tester's entry %d re-sent only to %s", result.Refusal, starts, seededEntry, keyed)
				}
				assertPhase(t, pool, phase.Testing)
				return
			}
			if result.Refusal == nil || result.Refusal.Code != "PHASE_NOT_RESTARTED" {
				t.Fatalf("the restart for %s = %+v, want PHASE_NOT_RESTARTED: the step is %s's", tc.token, result.Refusal, keyed)
			}
			if len(starts) != 0 {
				t.Fatalf("the refused restart queued %+v, want nothing", starts)
			}
			assertPhase(t, pool, phase.Testing)
		})
	}

	t.Run("a retry before the first gate opens", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
		token := agentClaim(t, root.Key, "implementer")
		result := applyFacts(t, pool, engine)("retry", intake.RestartPhase{Issue: root.Key, Role: claim.RoleImplementer, Claim: token})
		if result.Refusal == nil || result.Refusal.Code != "PHASE_NOT_RESTARTED" {
			t.Fatalf("the retry = %+v, want PHASE_NOT_RESTARTED before any step runs", result.Refusal)
		}
		if starts := superviseRowsOf(t, pool, root.Key, "start"); len(starts) != 0 {
			t.Fatalf("the refused retry queued %+v, want nothing: no step runs at admitted", starts)
		}
		assertPhase(t, pool, phase.Admitted)
		assertTask(t, tasksOf(t, pool, engine, root.Key), "a", record.TaskWaiting, record.TaskPlace{})

		firstStep(t, pool, engine, root.Key)
		starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer)
		if len(starts) != 1 || starts[0].Entry != 1 || starts[0].ResendEntry || startClaim(t, root.Key, starts[0]) != token {
			t.Fatalf("opening the gate queued %+v, want the first numbered entry for %s", starts, token)
		}
	})
}
