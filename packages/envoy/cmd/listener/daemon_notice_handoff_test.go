package main

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestADaemonNoticeToAStoppedAgentIsRefusedInsteadOfHandedOff(t *testing.T) {
	t.Parallel()
	d, client := keptRoleDeps(t)
	entry := legionAgentEntry("ses_stopped_daemon_notice", "INFRA-208", "tester")
	withLegionAgent(t, d, entry)
	keep, handoff := false, false
	payload := `{"head":"sha-1","kind":"conflict"}`
	body := listenerwire.PublishRequest{
		MessageBody: listenerwire.MessageBody{Message: "the pull request conflicts with its base", Payload: &payload, DedupeKey: "control-default-handoff"},
		Topic:       contracts.RoleTopicPrefix + entry.RoleToken,
		Keep:        &keep,
	}
	publish := func() (int, []byte) {
		t.Helper()
		wire, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		response, _ := publishToRole(t, d, entry.RoleToken, string(wire))
		return response.Code, response.Body.Bytes()
	}

	status, answer := publish()
	var accepted listenerwire.PublishResponse
	if status != http.StatusOK || json.Unmarshal(answer, &accepted) != nil || accepted.Recipient != entry.SessionID || accepted.Holder != "" {
		t.Fatalf("control: a publish without the handoff field returned %d %s, want a hand-off to %s and no live holder", status, answer, entry.SessionID)
	}
	if count, _ := handoffs(t, client, entry.SessionID); count != 1 {
		t.Fatalf("control: the stream holds %d hand-offs, want 1", count)
	}

	body.Handoff = &handoff
	body.DedupeKey = "legion-outbox:conflict-notice"
	for attempt := range 3 {
		status, answer = publish()
		var refusal struct {
			Reason string `json:"reason"`
		}
		if status != http.StatusNotFound || json.Unmarshal(answer, &refusal) != nil || refusal.Reason != "unclaimed" {
			t.Fatalf("attempt %d: a daemon notice returned %d %s, want 404 unclaimed so its outbox row retries", attempt+1, status, answer)
		}
		if count, _ := handoffs(t, client, entry.SessionID); count != 1 {
			t.Fatalf("attempt %d: the stream holds %d hand-offs, want only the control's 1", attempt+1, count)
		}
		assertNothingKept(t, client, entry.RoleToken)
	}
}

func TestAConnectedOnlyDequeueCannotReachAReplacementProcess(t *testing.T) {
	t.Parallel()
	rig := newKnownSessionRig(t)
	const control, target = "ses_dequeue_control", "ses_dequeue_merger"
	for _, id := range []string{control, target} {
		rig.register(t, id, nil)
		rig.stop(t, id)
	}
	controlSend := rig.send(t, control, map[string]any{
		"message": "the pull request left the merge queue", "idempotency_key": "unfenced-dequeue", "handoff": false,
	})
	if controlSend.status != http.StatusOK {
		t.Fatalf("the stopped-target control with handoff disabled answered %d %s, want 200", controlSend.status, controlSend.raw)
	}
	if n := rig.storedOn(t, contracts.LegacyAgentSubject(control)); n != 1 {
		t.Fatalf("the control stored %d messages for its stopped session, want one", n)
	}

	refused := rig.send(t, target, map[string]any{
		"message": "the pull request left the merge queue", "idempotency_key": "connected-dequeue",
		"handoff": false, "connected_only": true,
	})
	if refused.status != http.StatusConflict {
		t.Fatalf("the dequeue for the disconnected merger answered %d %s, want 409", refused.status, refused.raw)
	}
	subject := contracts.LegacyAgentSubject(target)
	if n := rig.storedOn(t, subject); n != 0 {
		t.Fatalf("the stopped merger's session has %d stored messages, want none", n)
	}

	startSessionStandIn(t, rig.url, target, answerDone)
	rig.register(t, target, deliveryModes(map[string]any{
		"delivery": map[string]any{"consumer": true, "epoch": "epoch-dequeue-replacement"},
	}))
	if n := rig.storedOn(t, subject); n != 0 {
		t.Fatalf("the replacement resumed a session with %d stored messages, want none", n)
	}
	sent := rig.send(t, target, map[string]any{
		"message": "the new process is connected", "idempotency_key": "live-dequeue-control",
		"handoff": false, "connected_only": true,
	})
	if sent.status != http.StatusOK {
		t.Fatalf("the connected replacement control answered %d %s, want 200", sent.status, sent.raw)
	}
	if n := rig.storedOn(t, subject); n != 1 {
		t.Fatalf("the replacement's connected control stored %d messages, want one", n)
	}
}
