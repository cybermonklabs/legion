package api

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func ownerReportCounts(t *testing.T, h *harness) (facts, outbox int) {
	t.Helper()
	if err := h.store.Pool().QueryRow(t.Context(), `select count(*) from processed_events where source='github'`).Scan(&facts); err != nil {
		t.Fatal(err)
	}
	return facts, outboxRowsOf(t, h, "LEGION-208")
}

// testOriginalOwnerRouteRows covers an acceptance fail with no implementation before it, a
// sub-architect above the owner, a child's restarted architect, and the default acceptance with no
// plan rows. TestCompleteStepIsTheOwnersReportOfItsOwnStep calls it.
func testOriginalOwnerRouteRows(t *testing.T) {
	const key = "LEGION-208"
	for _, tc := range []struct {
		words    string
		position int
	}{{"acceptance:owner implementer", 1}, {"tester acceptance:owner", 2}} {
		parallelOwnerReportRow(t, "acceptance fail with no implementation before it: "+tc.words, func(t *testing.T, github *handoffGitHub) {
			h, facts := newHandoffHarness(t, github, nil, nil)
			seedIssueAt(t, h, key, phase.Admitted)
			seedOwnerPlan(t, h, key, tc.words, record.ReportedPlace(tc.position))
			run := restartOwnerRun(t, h, ownerRunAt(t, h, key, "a", tc.position), 4)
			owner := newLiveClaim(t, h, key, claim.RoleArchitect)
			body := ownerReportBody(t, owner, run, map[string]any{"verdict": "fail", "commit": headSHA, "summary": "the widget does not render"})
			taken(t, "complete_step", completeStep(h, body))
			fact, ok := oneOwnerFact(t, facts).(intake.HandoffComplete)
			if !ok || fact.Issue != key || fact.Role != claim.RoleAcceptance || fact.OwnerRun != run.Ref || fact.Claim != owner.token || fact.OwnerRun.Position() != tc.position || fact.Entry != 4 || fact.ReturnTo != 0 || fact.Verdict != "fail" || fact.Commit != headSHA || fact.Summary != "the widget does not render" {
				t.Fatalf("first/no-implementation acceptance fail = %#v", fact)
			}
		})
	}
	parallelOwnerReportRow(t, "a sub-architect above the owner", func(t *testing.T, github *handoffGitHub) {
		h, facts := newHandoffHarness(t, github, nil, nil)
		seedTree(t, h, "LEGION-1", "LEGION-2")
		parent := "LEGION-2"
		if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			return record.NewStore().PutIssue(ctx, tx, record.Issue{Key: "LEGION-3", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Tree: "LEGION-1", Project: testProject, Title: "LEGION-3", Parent: &parent, Phase: phase.Admitted, Generation: 1, Status: "in_progress"})
		}); err != nil {
			t.Fatal(err)
		}
		seedOwnerPlan(t, h, "LEGION-3", "implementer:owner reviewer", record.ReportedPlace(1))
		run := ownerRunAt(t, h, "LEGION-3", "a", 1)
		above := newLiveClaimIn(t, h, "LEGION-1", "LEGION-2", claim.RoleArchitect)
		message := refused(t, completeStep(h, ownerReportBody(t, above, run, map[string]any{"commit": headSHA})), 403, "NOT_THE_OWNER")
		if !strings.Contains(message, string(above.token)) || !strings.Contains(message, "legion-legion-legion-3-architect") {
			t.Fatalf("owner refusal = %q", message)
		}
		noOwnerFact(t, facts)
		if current := ownerRunAt(t, h, "LEGION-3", "a", 1); current.Ref != run.Ref || current.Mark != record.RunOpen {
			t.Fatalf("ancestor changed %+v", current)
		}
	})
	t.Run("a child's restarted architect reports its step, not its root", func(t *testing.T) {
		h, _, facts := workflowHarness(t)
		const root = "LEGION-207"
		seedTree(t, h, root, key)
		for _, issue := range []string{root, key} {
			setIssue(t, h, issue, func(issue *record.Issue) { issue.Phase, issue.Generation = phase.Admitted, 1 })
		}
		seedOwnerPlan(t, h, key, "implementer:owner reviewer", record.ReportedPlace(1))
		seedPullRequest(t, h, key, headSHA)
		run := ownerRunAt(t, h, key, "a", 1)
		above := newLiveClaim(t, h, root, claim.RoleArchitect)
		refused(t, completeStep(h, ownerReportBody(t, above, run, map[string]any{"commit": headSHA, "handoffId": above.writeHandoff("implement", 1), "handoffVersion": 1})), 403, "NOT_THE_OWNER")
		noOwnerFact(t, facts)
		if current := ownerRunAt(t, h, key, "a", 1); current.Ref != run.Ref || current.Mark != record.RunOpen {
			t.Fatalf("root changed %+v", current)
		}
		own := newLiveClaimIn(t, h, root, key, claim.RoleArchitect)
		taken(t, "complete_step", completeStep(h, ownerReportBody(t, own, run, map[string]any{"commit": headSHA, "handoffId": own.writeHandoff("implement", 1), "handoffVersion": 1})))
		if at := issuePhaseOf(t, h, key); at != phase.Reviewing {
			t.Fatalf("child stands in %s, want reviewing", at)
		}
		if current := ownerRunAt(t, h, key, "a", 1); current.Mark != record.RunEnded {
			t.Fatalf("child run remains %+v", current)
		}
	})
	for _, mode := range []string{"pass", "fail", "another claim", "another step"} {
		t.Run("migrated legacy default acceptance: "+mode, func(t *testing.T) {
			h, _, facts := workflowHarness(t)
			seedIssueAt(t, h, key, phase.Accepting)
			run := ownerRunAt(t, h, key, "default", 5)
			h.handoffs.issues = map[string]dispatch.Issue{key: {Key: key, Status: "needs_review", LastSeq: 7}}
			recordSaw(t, h, key, "needs_review", "needs_review", 7)
			owner := newLiveClaim(t, h, key, claim.RoleArchitect)
			if mode == "another claim" {
				seedIssueAt(t, h, "LEGION-900", phase.Admitted)
				owner = newLiveClaim(t, h, "LEGION-900", claim.RoleArchitect)
			}
			fields := map[string]any{"verdict": "pass", "commit": headSHA}
			if mode == "fail" {
				fields["verdict"] = "fail"
			}
			if mode == "another step" {
				fields["step"] = 4
			}
			answer := completeStep(h, ownerReportBody(t, owner, run, fields))
			switch mode {
			case "another claim", "another step":
				status, code := 409, "OWNER_STEP_NOT_RUNNING"
				if mode == "another claim" {
					status, code = 403, "NOT_THE_OWNER"
				}
				refused(t, answer, status, code)
				noOwnerFact(t, facts)
				assertIssuePhase(t, h, phase.Accepting)
				if current := ownerRunAt(t, h, key, "default", 5); current.Ref != run.Ref || current.Mark != record.RunOpen {
					t.Fatalf("refusal changed %+v", current)
				}
			default:
				taken(t, "complete_step", answer)
				after := phase.Retro
				if mode == "fail" {
					after = phase.Implementing
				}
				assertIssuePhase(t, h, after)
			}
		})
	}
}

func testOwnersReportWithChangedTreeGeneration(t *testing.T) {
	t.Run("a corrected report after the tree generation rose", func(t *testing.T) {
		const root, child = "LEGION-207", "LEGION-208"
		github := newHandoffGitHub(t)
		github.set(func(g *handoffGitHub) { g.fail["pulls"] = 500 })
		h := newWorkflowHandoffHarness(t, github, io.Discard)
		seedTree(t, h, root, child)
		for _, key := range []string{root, child} {
			setIssue(t, h, key, func(issue *record.Issue) { issue.Phase, issue.Generation = phase.Admitted, 1 })
		}
		seedOwnerPlan(t, h, child, "implementer:owner reviewer", record.ReportedPlace(1))
		owner := newLiveClaimIn(t, h, root, child, claim.RoleArchitect)
		run := ownerRunAt(t, h, child, "a", 1)
		handoff := owner.writeHandoff("implement", 1)
		report := func() map[string]any {
			return ownerReportBody(t, owner, run, map[string]any{"commit": headSHA, "handoffId": handoff, "handoffVersion": 1})
		}
		taken(t, "complete_step", completeStep(h, report()))
		if current := ownerRunAt(t, h, child, "a", 1); current.Ref != run.Ref || current.Mark != record.RunOpen {
			t.Fatalf("first report changed %+v", current)
		}
		readmitRoot(t, h, root)
		refused(t, completeStep(h, report()), 409, "HANDOFF_NOT_NEW")
		if current := ownerRunAt(t, h, child, "a", 1); current.Ref != run.Ref || current.Mark != record.RunOpen {
			t.Fatalf("tree generation changed child's run: %+v", current)
		}
	})
}
