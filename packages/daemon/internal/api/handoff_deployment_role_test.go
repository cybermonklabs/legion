package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

func seedCheckerStep(t *testing.T, h *harness, key string) {
	t.Helper()
	err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		v := record.PlanVersion{Issue: key, Generation: 1, Version: 2, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: "legion-legion-" + claim.Token(key) + "-architect"}
		task := record.PlanTask{Issue: key, Generation: 1, Task: "a", PlanVersion: 2, BlockText: "Build the widget.", State: record.TaskWaiting}
		steps := []record.PlanStep{
			{Issue: key, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: plan.TypeImplementation},
			{Issue: key, Generation: 1, Task: "a", Position: 2, Role: "checker", Type: plan.TypeTesting},
		}
		if err := records.PutPlan(ctx, tx, v, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps)); err != nil {
			return err
		}
		return records.PutPlanRoles(ctx, tx, key, 1, 2, []record.PlanRole{
			{Issue: key, Generation: 1, Role: "checker", PlanVersion: 2, Type: plan.TypeTesting, Prompt: "# Checker"},
			{Issue: key, Generation: 1, Role: "critic", PlanVersion: 2, Type: plan.TypeReview, Prompt: "# Critic"},
		})
	})
	if err != nil {
		t.Fatalf("seed the checker's step of %s: %v", key, err)
	}
}

func assertFailureText(t *testing.T, recorder *httptest.ResponseRecorder, status int, code, text string) {
	t.Helper()
	if recorder.Code != status {
		t.Fatalf("status = %d, want %d; body %s", recorder.Code, status, recorder.Body)
	}
	var failure Failure
	if err := json.Unmarshal(recorder.Body.Bytes(), &failure); err != nil {
		t.Fatalf("decode %s: %v", recorder.Body, err)
	}
	if failure.Code != code || failure.Error != text {
		t.Fatalf("refusal = %s %q, want %s %q", failure.Code, failure.Error, code, text)
	}
}
