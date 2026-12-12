//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestAnUnkeptFirstMessageDoesNotStartARole tests the listener's real pre-storage report.
func TestAnUnkeptFirstMessageDoesNotStartARole(t *testing.T) {
	issuer, identity := firstMessageIdentity(t)
	r := startRig(t, rigOptions{script: "scripts/e2e/first-message-unkept.sh", model: rigModelStandin, dispatch: true,
		listenerBinary: testbuild.EnvoyBinary(t, "./cmd/listener"), dispatchTokenFile: identity,
		listenerEnv: []string{"ENVOY_OIDC_ISSUER=" + issuer, "ENVOY_OIDC_AUDIENCE=" + firstMessageAudience,
			"ENVOY_OIDC_ACCOUNTS=" + firstMessageDispatchPrincipal, "ENVOY_DISPATCH_PRINCIPAL=" + firstMessageDispatchPrincipal}})
	dispatchCall(t, r.scratch.base, http.MethodPost, "/api/v1/projects", map[string]string{"key": r.cfg.Project, "name": "Unkept first-message proof"}, nil)
	var created struct {
		Key string `json:"key"`
	}
	dispatchCall(t, r.scratch.base, http.MethodPost, "/api/v1/issues", map[string]any{"project": r.cfg.Project, "title": "Unkept message proof"}, &created)
	issue := created.Key
	if issue == "" || !claim.KeyOfProject(r.cfg.Project, issue) {
		t.Fatalf("issue %q is not in %s", issue, r.cfg.Project)
	}
	implementer, tester := r.token(issue, claim.RoleImplementer), r.token(issue, claim.RoleTester)
	r.seed(rigSeed{issue: issue, phase: phase.Implementing, role: claim.RoleImplementer, task: "Implement the issue."})
	seedFirstMessagePlan(t, r, issue, implementer)
	assertFirstMessageClaimVisible(t, r, implementer)
	r.boot()
	r.awaitReady(implementer)

	body, err := json.Marshal(map[string]any{"topic": "notifications.role." + string(tester), "message": "UNKEPT-FIRST-MESSAGE", "source": "agent",
		"source_session": "rig-launch", "idempotency_key": "unkept-" + issue, "keep": false})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, r.front.url+"/v1/messages/publish", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+r.listenerToken)
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("publish the unkept message: %v", err)
	}
	answer, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("unkept publish = %d %s, want 404", response.StatusCode, answer)
	}
	firstMessageAwaitWakeAck(t, r, tester, false, 0)
	var queued int
	if err := r.st.Pool().QueryRow(testwait.Context(t), `select count(*) from outbox where kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'wakeKind' = 'role_message' and payload->>'wakeDetail' = $1`, string(tester)).Scan(&queued); err != nil {
		t.Fatal(err)
	}
	if queued != 0 {
		t.Fatalf("unkept message created %d first-message starts, want none", queued)
	}
	assertNoFirstMessageClaim(t, r, tester)

	// The same recipient starts when the listener actually keeps its next message.
	text := "KEPT-FIRST-MESSAGE-" + issue
	if err := rigPublishKept(testwait.Context(t), r.front.url, r.listenerToken, "notifications.role."+string(tester), text, nil, "kept-after-"+issue, rigLaunchSession); err != nil {
		t.Fatal(err)
	}
	firstMessageAwaitWakeAck(t, r, tester, true, 0)
	firstMessageAwaitInput(t, r, tester, text)
	waitFirstMessageStartSettled(t, r, issue, tester)
	assertOneFirstMessageProcess(t, r, tester)
}
