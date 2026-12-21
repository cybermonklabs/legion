package api

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func seedProberStep(t *testing.T, h *harness, typ plan.Type) {
	t.Helper()
	const key = "LEGION-208"
	ctx, records := context.Background(), record.NewStore()
	version := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
		GivenBy: "owner", GivenAt: time.Date(2026, 12, 5, 6, 0, 0, 0, time.UTC)}
	task := record.PlanTask{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Build and probe the widget.", State: record.TaskWaiting}
	steps := []record.PlanStep{
		{Issue: key, Generation: 1, Task: "a", Position: 1, Role: string(claim.RoleImplementer), Type: plan.TypeImplementation, Agent: "implementer"},
		{Issue: key, Generation: 1, Task: "a", Position: 2, Role: "prober", Type: typ, Agent: "prober"},
	}
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPlan(ctx, tx, version, []record.PlanTask{task}, steps); err != nil {
			return err
		}
		if err := records.PutPlanRoles(ctx, tx, key, 1, 1, []record.PlanRole{{Issue: key, Generation: 1, Role: "prober", PlanVersion: 1,
			Type: typ, Prompt: "# Prober\n\nProbe the change."}}); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", key, err)
	}
	seedIssueAt(t, h, key, phase.Step)
	seedEntry(t, h, key, "prober", 1)
}

// A role the issue's plan defines reports its step as a role of the deployment does, by the role's
// grammar alone (claim.IsDeploymentRole: a role outside Legion's six): the prober's verdict pass,
// with the commit it read, is taken, and its step moves the task on to the retro; its completion
// with no verdict is refused STEP_VERDICT_REQUIRED, and nothing moves; and a role of Legion's but
// the tester, the implementer, is still refused a verdict (VERDICT_ROLE_FORBIDDEN).
//
// The controls, run by hand: with deploymentRole false the prober's pass is refused
// VERDICT_ROLE_FORBIDDEN and its completion with no verdict is taken; with the VERDICT_ROLE_FORBIDDEN
// check taken out the implementer's verdict is taken.
func TestARoleOfThePlanReportsItsStepWithAVerdict(t *testing.T) {
	t.Run("the prober's pass with its commit", func(t *testing.T) {
		h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard)
		seedProberStep(t, h, plan.TypeTesting)
		prober := newLiveClaim(t, h, "LEGION-208", "prober")
		takeTask(t, h, prober.token, "outbox:prober", "Probe the change.", 1, 1)
		completion(t, h.complete(HandoffCompleteRequest{GrantID: prober.grant(t), Summary: "every probe holds", Verdict: "pass", Commit: "bbccdd"}))
		assertIssuePhase(t, h, phase.Retro)
	})
	t.Run("the prober's completion with no verdict", func(t *testing.T) {
		h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard)
		seedProberStep(t, h, plan.TypeTesting)
		prober := newLiveClaim(t, h, "LEGION-208", "prober")
		takeTask(t, h, prober.token, "outbox:prober", "Probe the change.", 1, 1)
		refused(t, h.complete(HandoffCompleteRequest{GrantID: prober.grant(t), Summary: "every probe holds", Commit: "bbccdd"}),
			http.StatusBadRequest, "STEP_VERDICT_REQUIRED")
		assertIssuePhase(t, h, phase.Step)
	})
	t.Run("the implementer's verdict", func(t *testing.T) {
		h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard)
		seedIssueAt(t, h, "LEGION-208", phase.Implementing)
		implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
		refused(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Verdict: "pass", Commit: "bbccdd"}),
			http.StatusBadRequest, "VERDICT_ROLE_FORBIDDEN")
		assertIssuePhase(t, h, phase.Implementing)
	})
}

func TestAReviewGivenNoPullRequestCannotSwitchToOne(t *testing.T) {
	for _, added := range []bool{true, false} {
		name := "still no pull request"
		if added {
			name = "the run acquired a pull request after delivery"
		}
		t.Run(name, func(t *testing.T) {
			const key = "LEGION-208"
			h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard)
			seedProberStep(t, h, plan.TypeReview)
			prober := newLiveClaim(t, h, key, "prober")
			run := entryRunOf(t, h, key, "prober")
			if run.Mark != record.RunOpen || run.Claim != prober.token || run.PullRequest != nil {
				t.Fatalf("configured review run = %+v; want the prober's open run with no pull request", run)
			}
			given := record.PullRequestSnapshot{Known: true}
			recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
				return records.GiveRunTask(ctx, tx, run.Ref, run.Entry.Task, given)
			})
			takeTask(t, h, prober.token, "outbox:prober", "Review the change.", 1, 1)
			if added {
				seedPullRequest(t, h, key, headSHA)
			}
			run = entryRunOf(t, h, key, "prober")
			if run.Entry.GivenPull != given || added && !run.PullRequest.Names("acme/widgets", 42) || !added && run.PullRequest != nil {
				t.Fatalf("run given pull request = %+v, current pull request = %+v; want known-empty and current #42 only when added", run.Entry.GivenPull, run.PullRequest)
			}

			answer := h.complete(HandoffCompleteRequest{GrantID: prober.grant(t), Summary: "approved", Verdict: "approve", Commit: headSHA})
			if added {
				refused(t, answer, http.StatusConflict, "REVIEW_PULL_REQUEST_MOVED")
				if keys := completionKeys(t, h, key); len(keys) != 0 || len(h.handoffs.written) != 0 {
					t.Fatalf("refusal left completion keys %v and Dispatch records %+v; want neither", keys, h.handoffs.written)
				}
				assertIssuePhase(t, h, phase.Step)
				return
			}
			completion(t, answer)
			if row := phaseRowOf(t, h, key, "prober"); row == nil || row.Decision == nil || row.Decision.State != "approved" || row.Decision.Head != headSHA {
				t.Fatalf("review with no pull request stored %+v; want an approval at %s", row, headSHA)
			}
		})
	}
}

func TestALegacyConfiguredReviewUsesReviewVerdicts(t *testing.T) {
	for _, tc := range []struct {
		verdict, decision string
		old               bool
	}{
		{verdict: "approve", decision: "approved"},
		{verdict: "changes", decision: "changes_requested"},
		{verdict: "pass"},
		{verdict: "fail"},
		{verdict: "pass", decision: "approved", old: true},
		{verdict: "fail", decision: "changes_requested", old: true},
	} {
		t.Run(fmt.Sprintf("%s old=%t", tc.verdict, tc.old), func(t *testing.T) {
			const key = "LEGION-208"
			h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard)
			seedProberStep(t, h, plan.TypeReview)
			prober := newLiveClaim(t, h, key, "prober")
			recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, _ record.Store) error {
				_, err := tx.Exec(ctx, `update step_starts set record = record - 'role' - 'type' where issue = $1 and role = 'prober' and entry = 1`, key)
				return err
			})
			if run := entryRunOf(t, h, key, "prober"); run.Kept.Type != "" || run.Entry.Entry != 1 || run.Claim != prober.token {
				t.Fatalf("legacy review run = %+v; want the prober's entry 1 without a kept step type", run)
			}
			takeTask(t, h, prober.token, "outbox:prober", "Review the change.", 1, 1)
			if tc.old {
				h.makeStale(t, prober.token, prober.session, prober.secret, entryNumber(reviewerCompletionVerdictContract)-1)
			}
			req := HandoffCompleteRequest{GrantID: prober.grant(t), Summary: "reviewed", Verdict: tc.verdict, Commit: headSHA}
			if tc.decision == "" {
				answer := h.request(http.MethodPost, "/legion/v1/handoff/complete", req, http.Header{
					pluginContractHeader: {fmt.Sprint(entryNumber(reviewerCompletionVerdictContract) - 1)},
				})
				refused(t, answer, http.StatusBadRequest, "REVIEWER_VERDICT_REQUIRED")
				if keys := completionKeys(t, h, key); len(keys) != 0 {
					t.Fatalf("alias refusal spent completion keys %v; want none", keys)
				}
				return
			}
			completion(t, h.complete(req))
			if row := phaseRowOf(t, h, key, "prober"); row == nil || row.Decision == nil || row.Decision.State != tc.decision || row.Decision.Head != headSHA {
				t.Fatalf("configured review stored %+v; want %s at %s", row, tc.decision, headSHA)
			}
		})
	}
}

func TestANonreviewConfiguredWorkerCannotApprove(t *testing.T) {
	const key = "LEGION-208"
	h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard)
	seedProberStep(t, h, plan.TypeTesting)
	prober := newLiveClaim(t, h, key, "prober")
	takeTask(t, h, prober.token, "outbox:prober", "Probe the change.", 1, 1)
	req := HandoffCompleteRequest{GrantID: prober.grant(t), Summary: "tested", Verdict: "approve", Commit: headSHA}
	refused(t, h.complete(req), http.StatusBadRequest, "VERDICT_ROLE_FORBIDDEN")
	if keys := completionKeys(t, h, key); len(keys) != 0 {
		t.Fatalf("role refusal spent completion keys %v; want none", keys)
	}
	req.GrantID, req.Verdict = prober.grant(t), "pass"
	completion(t, h.complete(req))
	assertIssuePhase(t, h, phase.Retro)
}
