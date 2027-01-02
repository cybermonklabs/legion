package api

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (h *harness) registration(bootToken, session string, contract int) []byte {
	h.t.Helper()
	var header http.Header
	sent := DaemonAPIVersion()
	if contract != 0 {
		header = http.Header{pluginContractHeader: {strconv.Itoa(contract)}}
		sent = contract
	}
	recorder := h.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: bootToken, SessionID: session, OmpSessionFile: "/sessions/" + session + ".jsonl",
		AgentID: "agent-" + session, PluginContract: sent,
	}, header)
	if recorder.Code != http.StatusOK {
		h.t.Fatalf("register %s = %d, want 200; body %s", session, recorder.Code, recorder.Body)
	}
	return recorder.Body.Bytes()
}

func (h *harness) registeredRole(bootToken, session string, contract int) (claim.RegisterResponse, map[string]any) {
	h.t.Helper()
	body := h.registration(bootToken, session, contract)
	var registered claim.RegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil {
		h.t.Fatalf("decode the registration of %s: %v; body %s", session, err, body)
	}
	return registered, answerKeys(h.t, body)
}

func answerKeys(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var keys map[string]any
	if err := json.Unmarshal(body, &keys); err != nil {
		t.Fatalf("decode the answer %s: %v", body, err)
	}
	return keys
}

func wantReplaces(t *testing.T, what string, keys map[string]any, want string) {
	t.Helper()
	got, carried := keys["replaces"]
	switch {
	case want == "" && carried:
		t.Errorf("%s answered replaces %v, want no replaces key", what, got)
	case want != "" && got != want:
		t.Errorf("%s answered replaces %v (carried: %v), want %q", what, got, carried, want)
	}
}

func (h *harness) abandon(token claim.Token, session string) string {
	h.t.Helper()
	m, _ := h.supervisor.Machine(token)
	if err := m.Handle(h.ctx, supervise.RequestFreshSession{Claim: token, By: supervise.AskedByOperator}); err != nil {
		h.t.Fatalf("fresh session of %s: %v", token, err)
	}
	if got := m.Claim().Abandoned.Session; got != session {
		h.t.Fatalf("%s abandoned %q, want %s", token, got, session)
	}
	return h.bootToken(token)
}

func TestTheOperatorsControllerIsAnsweredNoReplaces(t *testing.T) {
	t.Parallel()
	h := newControllerHarness(t, false)
	for _, session := range []string{"ses_operator_first", "ses_operator_second"} {
		recorder := h.register(h.mintedSecret(), session)
		if recorder.Code != http.StatusOK {
			t.Fatalf("register %s with the controller capability = %d, want 200; body %s", session, recorder.Code, recorder.Body)
		}
		wantReplaces(t, "the operator's controller's registration of "+session, answerKeys(t, recorder.Body.Bytes()), "")
	}
}
