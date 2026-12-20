package workflow

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// claimFieldsIssue is LEGION-208 in testing, the issue of these tests.
func claimFieldsIssue() record.Issue {
	return record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Title: "Workflow", Tree: "LEGION-208", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U", LastDispatchSeq: 1, HandedOver: true}
}

// A hook prompt names the claim of the agent that works its role's step in the round the move
// opened (record.HookPrompt.Claim): here the agent of key a, `…-implementer`, on the tester's step.
// The control is the tester's own claim working its step, whose prompt carries no `claim` key.
func TestAHookPromptNamesTheAgentOfItsRolesStep(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		step  string
		agent claim.Role
		want  claim.Token
	}{
		{name: "a keyed agent on the tester's step", step: "tester:a", agent: claim.RoleImplementer, want: wakeTokenOf(t, "LEGION-208", claim.RoleImplementer)},
		{name: "the tester's own claim", step: "tester", agent: claim.RoleTester},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			issue := claimFieldsIssue()
			seedIssue(t, pool, issue)
			seedStepsPlan(t, pool, issue.Key, issue.Generation, "implementer:a", tc.step)
			seedAt(t, pool, issue, phase.Testing)
			seedPhase(t, pool, record.PhaseRow{Issue: issue.Key, Role: claim.RoleTester, Claim: wakeTokenOf(t, issue.Key, tc.agent),
				StepTask: "a", StepPlace: 2, Entry: 1})
			seedRunAt(t, pool, issue.Key, issue.Generation, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 2},
				wakeTokenOf(t, issue.Key, tc.agent), record.RunEntry{Entry: 1}, stepClock, true)
			engine := testEngine(config.DesignGateRootIssues, nil)
			hook := Hook{Name: "review-again", On: HookEventWorkBack, Every: 1, Roles: []claim.Role{claim.RoleTester}, Prompt: "Test it again."}
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				s, err := firstScope(ctx, tx, engine, issue)
				if err != nil {
					return err
				}
				return engine.fireHook(ctx, tx, s, hook, phase.Reviewing, phase.Testing, 1, map[string]int{"reviewing-testing": 1}, nil)
			})
			rows := issueOutboxOf(t, pool, issue.Key, string(record.OutboxKindHookPrompt))
			if len(rows) != 1 {
				t.Fatalf("the firing wrote %d hook prompts, want one", len(rows))
			}
			var keys map[string]json.RawMessage
			if err := json.Unmarshal(rows[0].payload, &keys); err != nil {
				t.Fatalf("decode the hook prompt: %v", err)
			}
			var prompt record.HookPrompt
			if err := json.Unmarshal(rows[0].payload, &prompt); err != nil {
				t.Fatalf("decode the hook prompt: %v", err)
			}
			if _, carried := keys["claim"]; prompt.Claim != tc.want || carried != (tc.want != "") {
				t.Fatalf("the hook prompt names %q (claim key %t), want %q: %s", prompt.Claim, carried, tc.want, rows[0].payload)
			}
		})
	}
}

// Only the failure of the claim that works the role's step is that step's worker-died
// (intake.ClaimFailed.Claim), and neither failure holds the issue: here the agent of key a,
// `…-implementer`, works the tester's step. The failure of the tester's own claim, a fact that
// names no claim and so stands for the tester's own token (record.ClaimOrOwn), is told as the
// worker-died of a claim that does not work the phase; the failure naming key a's claim is told as
// the step's worker-died.
func TestOnlyTheFailureOfTheStepsWorkerIsItsWorkerDied(t *testing.T) {
	t.Parallel()
	keyed := wakeTokenOf(t, "LEGION-208", claim.RoleImplementer)
	for _, tc := range []struct {
		name       string
		named      claim.Token
		notWorking bool
	}{
		{name: "the failure of the tester's own claim", named: "", notWorking: true},
		{name: "the failure of the step's worker", named: keyed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			issue := claimFieldsIssue()
			seedIssue(t, pool, issue)
			seedStepsPlan(t, pool, issue.Key, issue.Generation, "implementer:a", "tester:a")
			seedAt(t, pool, issue, phase.Testing)
			seedPhase(t, pool, record.PhaseRow{Issue: issue.Key, Role: claim.RoleTester, Claim: keyed, StepTask: "a", StepPlace: 2, Entry: 1})
			seedRunAt(t, pool, issue.Key, issue.Generation, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 2},
				keyed, record.RunEntry{Entry: 1}, stepClock, true)
			if _, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "supervise", "supervise:tester:failed:"+string(tc.named),
				intake.ClaimFailed{Issue: issue.Key, Role: claim.RoleTester, Claim: tc.named, Reason: "the launch budget ran out"},
				testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
				t.Fatalf("apply the failure: %v", err)
			}
			if got := storedIssue(t, pool, issue.Key); got.Phase != phase.Testing || got.Hold != nil {
				t.Fatalf("%s after the failure = %s with hold %+v, want testing with no hold", issue.Key, got.Phase, got.Hold)
			}
			died := noticesOfKind(t, pool, issue.Key, "worker-died")
			if len(died) != 1 || strings.Contains(died[0].Reason, "does not work") != tc.notWorking {
				t.Fatalf("the worker-died notices after the failure = %+v, want one, saying the claim does not work the phase: %t", died, tc.notWorking)
			}
		})
	}
}

// A fact of a role's own claim names no claim (intake.NamedClaim, as ClaimFailedOf builds it), as a
// row of a role's own claim names none: with no plan that names a key, no fact names a claim. A
// fact of a keyed agent's claim names it.
func TestAFactOfARolesOwnClaimNamesNoClaim(t *testing.T) {
	t.Parallel()
	own := wakeTokenOf(t, "LEGION-208", claim.RoleTester)
	keyed := wakeTokenOf(t, "LEGION-208", claim.RoleImplementer)
	for _, tc := range []struct {
		token claim.Token
		want  claim.Token
	}{{own, ""}, {keyed, keyed}} {
		c := supervise.Claim{Token: tc.token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleTester}
		ready := intake.ClaimReady{Issue: c.Issue, Role: c.Role, Claim: intake.NamedClaim(c), Launch: 1}
		if ready.Claim != tc.want {
			t.Fatalf("the ready of %s names %q, want %q", tc.token, ready.Claim, tc.want)
		}
		if failed := intake.ClaimFailedOf(c, supervise.Limits{}); failed.Claim != tc.want {
			t.Fatalf("the failure of %s names %q, want %q", tc.token, failed.Claim, tc.want)
		}
	}
}
