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
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestAnUnkeptFirstMessageDoesNotStartARole tests the listener's real pre-storage report.
//
//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
func TestAnUnkeptFirstMessageDoesNotStartARole(t *testing.T) {
	r := startFirstMessageRig(t, "scripts/e2e/first-message-unkept.sh", "Unkept first-message proof", nil)
	issue := firstMessageIssue(t, r, "Unkept message proof", false)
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
