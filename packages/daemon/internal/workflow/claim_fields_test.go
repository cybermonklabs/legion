package workflow

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func claimFieldsIssue() record.Issue {
	return record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Title: "Workflow", Tree: "LEGION-208", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U", LastDispatchSeq: 1, HandedOver: true}
}

func TestAHookPromptNamesTheAgentOfItsRolesStep(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		step  string
		agent claim.Role
		ranAs claim.Role
		want  claim.Token
	}{
		{name: "a keyed agent on the tester's step", step: "tester:a", agent: claim.RoleImplementer, want: wakeTokenOf(t, "LEGION-208", claim.RoleImplementer)},
		{name: "the tester's own claim", step: "tester", agent: claim.RoleTester},
		{name: "the tester's own claim where a reviewer ran under an earlier plan", step: "tester", agent: claim.RoleReviewer, ranAs: claim.RoleReviewer},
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
				wakeTokenOf(t, issue.Key, tc.agent), record.RunEntry{Entry: 1}, stepClock, tc.ranAs == "")
			if tc.ranAs != "" {
				seedRecord(t, pool, func(tx pgx.Tx) error {
					_, err := tx.Exec(t.Context(), `update step_starts set role = $2 where issue = $1 and task = 'a' and (attempt).place = 2`, issue.Key, string(tc.ranAs))
					return err
				})
			}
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

func TestOnlyTheFailureOfTheStepsWorkerIsItsSteps(t *testing.T) {
	t.Parallel()
	keyed := wakeTokenOf(t, "LEGION-208", claim.RoleImplementer)
	for _, tc := range []struct {
		name    string
		named   claim.Token
		started bool
	}{
		{name: "the failure of the tester's own claim", named: ""},
		{name: "the failure of the step's worker", named: keyed, started: true},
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
			if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "supervise", "supervise:tester:failed:"+string(tc.named),
				intake.ClaimFailed{Issue: issue.Key, Role: claim.RoleTester, Claim: tc.named, Reason: "the launch budget ran out"},
				testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
				t.Fatalf("apply the failure: %v", err)
			}
			if got := storedIssue(t, pool, issue.Key); got.Phase != phase.Testing || got.Hold != nil {
				t.Fatalf("%s after the failure = %s with hold %+v, want testing with no hold", issue.Key, got.Phase, got.Hold)
			}
			starts := roleStartsOf(t, pool, issue.Key, claim.RoleTester)
			if started := len(starts) == 1 && starts[0].Entry == 1 && starts[0].ResendEntry; started != tc.started || !tc.started && len(starts) != 0 {
				t.Fatalf("the tester's starts after the failure = %+v, want entry 1 re-sent %t", starts, tc.started)
			}
		})
	}
}

func TestAPhaseWorkersPermanentInfrastructureFailureSpendsNoRetry(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	issue := claimFieldsIssue()
	keyed := wakeTokenOf(t, issue.Key, claim.RoleImplementer)
	seedIssue(t, pool, issue)
	seedStepsPlan(t, pool, issue.Key, issue.Generation, "implementer:a", "tester:a")
	seedAt(t, pool, issue, phase.Testing)
	place := record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 2}
	seedPhase(t, pool, record.PhaseRow{Issue: issue.Key, Role: claim.RoleTester, Claim: keyed, StepTask: place.Task, StepPlace: place.Place, Entry: 1})
	seedRunAt(t, pool, issue.Key, issue.Generation, place, keyed, record.RunEntry{Entry: 1}, stepClock, true)
	engine := testEngine(config.DesignGateRootIssues, nil)
	engine.cfg.LaunchFailureLimit = 2

	c := supervise.Claim{Issue: issue.Key, Role: claim.RoleTester}
	applyOwned(t, pool, engine, "stale-infrastructure-failure", permanentKubernetesClaimFailure(t, c, fault.LaunchWorker))
	if notices := noticesOfKind(t, pool, issue.Key, "worker-died"); len(notices) != 0 {
		t.Errorf("failure of the unassigned tester claim told %+v, want no notice", notices)
	}

	c.Token, c.LastStartRow = keyed, 21
	applyOwned(t, pool, engine, "current-infrastructure-failure", permanentKubernetesClaimFailure(t, c, fault.LaunchWorker))
	if got := storedIssue(t, pool, issue.Key); got.Phase != phase.Testing || got.Hold != nil {
		t.Errorf("the phase is %s with hold %+v, want testing with no hold", got.Phase, got.Hold)
	}
	if starts := roleStartsOf(t, pool, issue.Key, claim.RoleTester); len(starts) != 0 {
		t.Errorf("permanent infrastructure failure queued tester starts %+v, want none", starts)
	}
	if notices := noticesOfKind(t, pool, issue.Key, "worker-died"); len(notices) != 1 ||
		notices[0].Failure == nil || notices[0].Failure.LaunchFailures.Count != 0 || !strings.Contains(notices[0].Reason, "spent no retries") {
		t.Errorf("worker-died notices = %+v, want one with the unchanged launch budget", notices)
	}

	applyOwned(t, pool, engine, "agent-failure", intake.ClaimFailed{
		Issue: issue.Key, Role: claim.RoleTester, Claim: keyed, StartRow: 22, Cause: supervise.CauseDied,
	})
	if starts := roleStartsOf(t, pool, issue.Key, claim.RoleTester); len(starts) != 1 || !starts[0].ResendEntry {
		t.Errorf("first charged loss after the infrastructure failure queued starts %+v, want one resend below the cap of two", starts)
	}
	if stopped := noticesOfKind(t, pool, issue.Key, "worker-restarts-stopped"); len(stopped) != 0 {
		t.Errorf("restart limit notices = %+v after one charge, want none", stopped)
	}
}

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
