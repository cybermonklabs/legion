package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// Scratch test of INFRA-8609, not for merge: the step of a failed worker moves to another claim under the controller's request
// for a fresh session. The request changes nothing then.
func TestFJTStepMovedUnderTheFreshSessionOfAFailedWorker(t *testing.T) {
	t.Parallel()
	for _, moves := range []bool{false, true} {
		t.Run(map[bool]string{true: "moved", false: "control"}[moves], func(t *testing.T) {
			ctx := context.Background()
			engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
				Steps: config.DesignGateRootIssues.Steps()}, nil, workflowtest.Core)
			h := freshSessionHarness(t, engine)
			keyed, err := claim.NewToken(testProject, "LEGION-209", claim.RoleImplementer)
			if err != nil {
				t.Fatal(err)
			}
			keyedTester(t, h, keyed)
			if _, err := h.store.OpenTreeLifecycle(ctx, testProject, "LEGION-208", treelifecycle.AuthorityWorkflow); err != nil {
				t.Fatal(err)
			}
			m, _, _, err := h.supervisor.Create(ctx, supervise.Claim{Token: keyed, Project: testProject, Tree: "LEGION-208", Issue: "LEGION-209",
				Role: claim.RoleTester, Generation: 1, State: supervise.StateFailed, Session: "ses_keyed", SessionFile: "/tmp/keyed.jsonl",
				Failure: "its process died", FailureCause: supervise.CauseDied, FailedAt: time.Now()})
			if err != nil {
				t.Fatal(err)
			}
			if moves {
				h.supervisor.beforeMachine = func() { movesTheTesterStep(t, h) }
			}
			recorder := h.request(http.MethodPost, "/legion/v1/claims/fresh-session",
				ClaimRequest{GrantID: controllerGrant(t, h).GrantID, Issue: "LEGION-209", Role: string(claim.RoleTester)}, nil)
			after, starts := m.Claim(), testerStarts(t, h)
			t.Logf("FJT: moved %t: %d %s; the claim is %s on %q, starts %v", moves, recorder.Code, recorder.Body, after.State, after.Session, starts)
			if !moves {
				if recorder.Code >= 300 || after.Session != "" || len(starts) != 1 {
					t.Fatalf("UNKNOWN: the control was refused or left no start")
				}
				return
			}
			if recorder.Code < 400 || after.Session != "ses_keyed" || after.State != supervise.StateFailed || len(starts) != 0 {
				t.Fatalf("RED step-moved: the fresh session of a step that moved answered %d and left the claim %s on %q with the starts %v, want a refusal that changes nothing",
					recorder.Code, after.State, after.Session, starts)
			}
		})
	}
}
