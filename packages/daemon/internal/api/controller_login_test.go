package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func (h *harness) controllerLogin(started string) *httptest.ResponseRecorder {
	h.t.Helper()
	return h.request(http.MethodPost, "/legion/v1/grants", map[string]any{"secret": started}, nil)
}

func (h *harness) loggedInController(started string) string {
	h.t.Helper()
	recorder := h.controllerLogin(started)
	if recorder.Code != http.StatusOK {
		h.t.Fatalf("the controller's login = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	var grant GrantResponse
	decodeInto(h.t, recorder, &grant)
	return grant.GrantID
}

func (h *harness) wantController(grant string) {
	h.t.Helper()
	refused(h.t, h.request(http.MethodPost, "/legion/v1/issues/pod-update", PodUpdateRequest{GrantID: grant, Issue: "LEGION-208"}, nil),
		http.StatusNotFound, "NO_POD")
}

func TestAControllerLogsInWithTheSecretThatAPersonStartedItWith(t *testing.T) {
	t.Parallel()
	h := newControllerHarness(t, false)
	first := h.mintedSecret()
	h.registeredController(first, "ses_first")
	earlier := h.loggedInController(first)
	h.wantController(earlier)

	second := h.mintedSecret()

	refused(t, h.controllerLogin(first), http.StatusForbidden, "INVALID_CONTROLLER_CAPABILITY")
	refused(t, h.request(http.MethodPost, "/legion/v1/issues/pod-update", PodUpdateRequest{GrantID: earlier, Issue: "LEGION-208"}, nil),
		http.StatusForbidden, "GRANT_UNAVAILABLE")
	h.registeredController(second, "ses_second")
	h.wantController(h.loggedInController(second))
	refused(t, h.controllerLogin("never-minted"), http.StatusForbidden, "INVALID_CONTROLLER_CAPABILITY")
}

func TestAControllerLogsInWithTheBootTokenThatTheDaemonStartedItWith(t *testing.T) {
	t.Parallel()
	h := newControllerHarness(t, true)
	token, first := h.launchController()
	h.registeredController(first, "ses_first")
	h.wantController(h.loggedInController(first))
	agent, worker := h.launch("LEGION-208", claim.RoleImplementer)
	h.ready(agent, "ses_worker", 1)
	refused(t, h.controllerLogin(worker), http.StatusForbidden, "INVALID_CONTROLLER_CAPABILITY")

	h.relaunch(token)

	refused(t, h.controllerLogin(first), http.StatusForbidden, "INVALID_CONTROLLER_CAPABILITY")
	second := h.bootToken(token)
	h.registeredController(second, "ses_first")
	h.wantController(h.loggedInController(second))
	refused(t, h.controllerLogin(first), http.StatusForbidden, "INVALID_CONTROLLER_CAPABILITY")

	machine, _ := h.supervisor.Machine(token)
	if err := machine.Handle(h.ctx, supervise.RequestStop{Claim: token, By: supervise.AskedByOperator}); err != nil {
		t.Fatalf("stop the controller: %v", err)
	}
	refused(t, h.controllerLogin(second), http.StatusForbidden, "INVALID_CONTROLLER_CAPABILITY")
}

func TestALaunchedControllersBootTokenIsNoLoginWhereAPersonStartsTheController(t *testing.T) {
	t.Parallel()
	h := newControllerHarness(t, false)
	_, boot := h.launchController()

	refused(t, h.controllerLogin(boot), http.StatusForbidden, "INVALID_CONTROLLER_CAPABILITY")
}
