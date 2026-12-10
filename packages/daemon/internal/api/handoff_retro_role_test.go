package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func coderDeployment() plan.Deployment {
	d := checkerDeployment()
	d.Roles["coder"] = plan.RoleDef{Name: "coder", Type: plan.TypeImplementation}
	return d
}

func coderHarness(t *testing.T) (*harness, *factRecorder) {
	t.Helper()
	h, _, facts := newWorkflowHarness(t, workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), ReviewRoundCap: 3, Deployment: coderDeployment()})
	return h, facts
}

func seedCoderAt(t *testing.T, h *harness, key string, at phase.Phase) {
	t.Helper()
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		issue, err := records.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		version := record.PlanVersion{Issue: key, Generation: issue.Generation, Version: 2, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: "legion-legion-" + claim.Token(key) + "-architect"}
		task := record.PlanTask{Issue: key, Generation: issue.Generation, Task: "a", PlanVersion: 2, BlockText: "Build the widget.", State: record.TaskWaiting}
		steps := []record.PlanStep{
			{Issue: key, Generation: issue.Generation, Task: "a", Position: 1, Role: "coder", Type: plan.TypeImplementation},
			{Issue: key, Generation: issue.Generation, Task: "a", Position: 2, Role: "checker", Type: plan.TypeTesting},
		}
		if err := records.PutPlan(ctx, tx, version, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps)); err != nil {
			return err
		}
		_, err = recordtest.SeedAt(ctx, tx, records, *issue, at)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// The retro of a task whose step of the type implementation is a role of the deployment is that
// role's: on `coder checker` standing at the retro, the coder's rated retro is taken and moves the
// issue to merging; the coder's verdict `pass` on its retro is refused VERDICT_ROLE_FORBIDDEN; and
// an implementer, which works no step of this task, reports nothing, so the issue stays in retro.
func TestTheRetroOfARoleOfTheDeploymentIsReported(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	for _, tc := range []struct {
		name          string
		role          claim.Role
		verdict, code string
		after         phase.Phase
	}{
		{"its coder", "coder", "", "", phase.Merging},
		{"its coder cannot pass a retro", "coder", "pass", "VERDICT_ROLE_FORBIDDEN", phase.Retro},
		{"an implementer does no work on this task", claim.RoleImplementer, "", "", phase.Retro},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, facts := coderHarness(t)
			seedIssueAt(t, h, key, phase.Admitted)
			seedCoderAt(t, h, key, phase.Retro)
			seedPullRequest(t, h, key, headSHA)
			if tc.role == "coder" {
				seedEntry(t, h, key, tc.role, 1)
			}
			worker := newLiveClaim(t, h, key, tc.role)
			takeTask(t, h, worker.token, "outbox:77", "retro "+key, 1, 1)
			rating, reason := 4, "the steps fit the work"
			answer := h.complete(HandoffCompleteRequest{GrantID: worker.grant(t), Summary: "retro done", Commit: headSHA, Verdict: tc.verdict,
				PlanRating: &rating, PlanReason: &reason})
			taken := completionsOf(facts, tc.role)
			switch {
			case tc.code != "":
				refused(t, answer, http.StatusBadRequest, tc.code)
				if len(taken) != 0 {
					t.Fatalf("refused completion recorded %+v", taken)
				}
			case tc.after == phase.Retro:
				refused(t, answer, http.StatusConflict, "HANDOFF_NOT_CURRENT_PHASE")
				// The route hands the fact on and the workflow refuses it (TaskScope.stepIsOf, the
				// retro's report role), so the recorder before the engine holds it; what the
				// workflow took is the row, which holds no completion of the implementer.
				if row := phaseRowOf(t, h, key, claim.RoleImplementer); row != nil && row.Completed() {
					t.Fatalf("unrelated report recorded %+v", row)
				}
			default:
				completion(t, answer)
				if len(taken) != 1 || taken[0].Commit != headSHA || taken[0].Verdict != "" || taken[0].PlanRating == nil || taken[0].PlanRating.Rating != 4 {
					t.Fatalf("coder's retro completions = %+v", taken)
				}
			}
			assertIssuePhase(t, h, tc.after)
		})
	}
}

func TestALateReportOfTheRetroOfARoleOfTheDeploymentIsOfTheRetro(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	h, _ := coderHarness(t)
	seedIssueAt(t, h, key, phase.Admitted)
	seedCoderAt(t, h, key, phase.Merging)
	seedPullRequest(t, h, key, headSHA)
	// SeedEntry reads the ended retro's place and raises its entry on that real run.
	seedEntry(t, h, key, "coder", 1)
	coder := newLiveClaim(t, h, key, "coder")
	takeTask(t, h, coder.token, "outbox:77", "retro "+key, 1, 1)
	late := HandoffCompleteRequest{Summary: "retro done", Commit: headSHA}
	rated := late
	rated.GrantID, rated.PlanRating, rated.PlanReason = coder.grant(t), new(4), new("the steps fit the work")
	refused(t, h.complete(rated), http.StatusBadRequest, "PLAN_RATING_UNEXPECTED")
	late.GrantID = coder.grant(t)
	completion(t, h.complete(late))
	if row := phaseRowOf(t, h, key, "coder"); row == nil || !row.Completed() || row.HandoffCommit != headSHA {
		t.Fatalf("late retro row = %+v", row)
	}
	assertIssuePhase(t, h, phase.Merging)
}
