package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A withheld model inherited from a deployment role is identified by its real configuration key.
// Printing must not expose the value or change whether a plan may use that configured model.
func TestRegisterPlanNamesTheSourceOfAWithheldRolesModel(t *testing.T) {
	pasted := "ghp" + "_" + strings.Repeat("A", 36)
	cfg := config.Config{
		Models: []string{"m-one", "m-two"},
		Roles:  []config.Role{{Name: "checker", Type: plan.TypeTesting, Model: pasted}},
	}
	h, facts, statuses := planHarness(t)
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken,
		Controller: h.store, Grants: credential.New(nil), Pool: h.store.Pool(), Record: record.NewStore(),
		Handlers: []intake.Handler{facts}, Dispatch: statuses, Deployment: cfg.Deployment(),
	}).Handler
	architect := newLiveClaim(t, h, "LEGION-208", "architect")
	role := dispatch.DocumentBlock{ID: "prober", Type: plan.RoleBlockType,
		Attributes: map[string]string{"type": "testing", "model": "m-missing"}, Text: "Probe the change."}
	statuses.givePlan(planDoc, 4, role, taskBlock("a", "implementer prober acceptance:owner"))
	answer := registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 4)
	if answer.Code != http.StatusConflict {
		t.Fatalf("the unlisted model's plan returned %d, want 409: %s", answer.Code, answer.Body)
	}
	body := answer.Body.String()
	var refusal PlanRefusal
	decodeInto(t, answer, &refusal)
	if refusal.Code != "PLAN_REFUSED" {
		t.Fatalf("the unlisted model's refusal code = %q, want PLAN_REFUSED", refusal.Code)
	}
	if !strings.Contains(body, "roles.checker.model") || strings.Contains(body, "models entry 3") {
		t.Errorf("the refusal does not identify the configured role's model by its real key: %s", body)
	}
	if strings.Contains(body, pasted) {
		t.Error("the refusal exposed the fake token-shaped configured model")
	}
	if len(facts.recorded()) != 0 {
		t.Error("the refused plan recorded a fact")
	}
	role.Attributes["model"] = pasted
	statuses.givePlan(planDoc, 5, role, taskBlock("a", "implementer prober acceptance:owner"))
	if accepted := registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 5); accepted.Code != http.StatusOK {
		t.Errorf("the configured role's model lost membership: %d %s", accepted.Code, accepted.Body)
	}
}
