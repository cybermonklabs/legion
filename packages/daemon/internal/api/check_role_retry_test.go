package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func TestAResetOfAFailedCheckRoleGivesItsWholeBudgetAtEveryDoor(t *testing.T) {
	t.Parallel()
	doors := append([]freshSessionDoor{
		{"the operator's retry", supervise.AskedByOperator, func(t *testing.T, h *harness, issue string, role claim.Role, _ http.Header) *httptest.ResponseRecorder {
			t.Helper()
			return h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(freshSessionToken(t, issue, role))+"/retry", nil)
		}},
		{"the controller's retry", supervise.AskedByController, func(t *testing.T, h *harness, issue string, role claim.Role, stated http.Header) *httptest.ResponseRecorder {
			t.Helper()
			grant := controllerGrant(t, h)
			return h.request(http.MethodPost, "/legion/v1/agents/retry",
				ClaimRequest{GrantID: grant.GrantID, Issue: issue, Role: string(role)}, stated)
		}},
	}, freshSessionDoors()...)
	for _, door := range doors {
		t.Run(door.name, func(t *testing.T) {
			h := freshSessionHarness(t, &phaseRestarter{})
			token, _ := h.launchIn("LEGION-208", "LEGION-209", claim.RoleTester)
			h.ready(token, "ses_tester", 1)
			parent := "LEGION-208"
			h.recordIssue(record.Issue{
				Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208", Project: testProject,
				Title: "LEGION-209", Parent: &parent, Phase: phase.Done, Generation: 1, Status: "done",
			})
			refused := fake.SpawnResult{Err: errors.New("the pod died in workspace-init")}
			h.runtime.ScriptResume(refused, refused)
			m, _ := h.supervisor.Machine(token)
			loc := m.Claim().Locator
			if loc == nil {
				t.Fatal("the ready tester runs no process")
			}
			if err := m.Handle(h.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *loc, Kind: runtime.Gone}}); err == nil {
				t.Fatal("the relaunches the runtime refused answered no error")
			}
			if exhausted := h.stored(token); exhausted.State != supervise.StateExhausted || exhausted.Budgets.LaunchFailures != 3 {
				t.Fatalf("the tester before the reset = %s with budgets %+v, want it exhausted with its launch budget of 3 spent", exhausted.State, exhausted.Budgets)
			}

			recorder := door.ask(t, h, "LEGION-209", claim.RoleTester, nil)

			if recorder.Code != http.StatusOK && recorder.Code != http.StatusAccepted {
				t.Fatalf("%s = %d, want 200 or 202; body %s", door.name, recorder.Code, recorder.Body)
			}
			if after := h.stored(token); supervise.IsGone(after.State) || after.Budgets != (supervise.Budgets{}) {
				t.Fatalf("the tester after %s = %s with budgets %+v, want it relaunched with its whole budget", door.name, after.State, after.Budgets)
			}
		})
	}
}
