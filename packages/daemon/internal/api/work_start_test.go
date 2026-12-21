package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestOnlyAnOwnersDesignCompletionStartsWork(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	const document = "04d1fab2-4602-47df-b107-e3d4589742c1"
	for _, withPlan := range []bool{false, true} {
		name, wantTask := "project default", "default"
		if withPlan {
			name, wantTask = "owner plan", "specified"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			h, engine, _ := newWorkflowHarness(t, workflow.Config{Project: testProject, Repositories: testRepositories,
				Steps: config.DesignGateRootIssues.Steps()})
			seedIssueAt(t, h, key, phase.Admitted)
			owner := newLiveClaim(t, h, key, claim.RoleArchitect)
			worker := newLiveClaim(t, h, key, claim.RoleImplementer)
			h.handoffs.issues = map[string]dispatch.Issue{key: {Key: key, Status: "in_progress"}}
			if withPlan {
				h.handoffs.documents = map[string]string{document: key}
				h.handoffs.approvals = map[string]dispatch.Approval{document: {State: "none", LatestVersion: 1}}
				h.handoffs.plans = map[string]dispatch.DocumentVersion{}
				h.handoffs.givePlan(document, 1, taskBlock(wantTask, "planner implementer reviewer"))
				answer := registerPlan(h, owner.grant(t), key, document, 1)
				if answer.Code != http.StatusOK {
					t.Fatalf("give plan: %d: %s", answer.Code, answer.Body.String())
				}
			}
			wantRuns := func(point string, want int) {
				t.Helper()
				var got int
				if err := h.store.Pool().QueryRow(ctx, `select count(*) from step_starts where issue = $1 and kind = 'step'`, key).Scan(&got); err != nil || got != want {
					t.Errorf("%s: step runs = %d (%v), want %d", point, got, err, want)
				}
			}
			complete := func(grant, report string, want int) {
				t.Helper()
				response := h.request(http.MethodPost, "/legion/v1/handoff/complete", map[string]any{
					"grantId": grant, "designComplete": true, "summary": "Design is complete", "report": report,
				}, nil)
				if response.Code != want {
					t.Errorf("complete design: %d: %s, want %d", response.Code, response.Body.String(), want)
				}
			}
			const report = `{"summary":"Use the issue plan."}`
			wantRuns("only a plan", 0)
			complete(worker.grant(t), report, http.StatusForbidden)
			wantRuns("non-owner completion", 0)
			complete(owner.grant(t), report, http.StatusOK)
			var recorded *record.StoredPlan
			if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				var err error
				records := record.NewStore()
				recorded, err = records.Plan(ctx, tx, key, 1)
				if err != nil || recorded == nil {
					return err
				}
				if err := intake.SerializeFacts(ctx, tx); err != nil {
					return err
				}
				issue, err := records.Issue(ctx, tx, key)
				if err != nil {
					return err
				}
				ctx = engine.OpenFact(ctx)
				if err := engine.StartFirstPhase(ctx, tx, *issue, nil); err != nil {
					return err
				}
				return engine.SettleFact(ctx, tx)
			}); err != nil {
				t.Fatal(err)
			}
			if recorded == nil || len(recorded.Tasks) != 1 || recorded.Tasks[0].Task != wantTask {
				t.Errorf("plan read at work start = %+v, want one task %q", recorded, wantTask)
			}
			wantRuns("first admitted step", 1)
			complete(owner.grant(t), report, http.StatusOK)
			complete(owner.grant(t), `{"summary":"A different report"}`, http.StatusConflict)
			wantRuns("retries", 1)
		})
	}
}

func TestAnEarlierArchitectRunCannotCompleteTheCurrentDesign(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	h, _, _ := newWorkflowHarness(t, workflow.Config{Project: testProject, Repositories: testRepositories})
	seedIssueAt(t, h, key, phase.Admitted)
	owner := newLiveClaim(t, h, key, claim.RoleArchitect)
	if _, err := h.store.Pool().Exec(t.Context(), `update issues set generation = 2, tree_generation = 2 where key = $1`, key); err != nil {
		t.Fatal(err)
	}
	response := h.complete(HandoffCompleteRequest{
		GrantID: owner.grant(t), DesignComplete: true, Summary: "Design complete.", Report: `{"summary":"Use the issue plan."}`,
	})
	refused(t, response, http.StatusConflict, "DESIGN_COMPLETION_STALE")
	if started := readIssue(t, h, key).WorkStart; started != nil {
		t.Fatalf("earlier architect recorded current work start: %+v", started)
	}
}
