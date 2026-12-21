package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

// TestADaemonsRolePublishUnderItsOwnSessionAsksForReceipts: the publish route marks a role
// message's keep with the sender's ask for receipts (Envoy-Keep-Receipts, bus.Keep.Receipts) for a
// publish on a Legion daemon's own broker token that names the daemon's own session as its sender
// (daemonSendsAsItself), and for no other: every forward and kept copy of the message then owes a
// receipt, and its dead letter carries the daemon's key. Each row publishes to a role nobody holds,
// so the message is kept on the role's lane (202), and reads the kept copy's headers. The controls
// are the shared bearer naming the daemon's session, which any caller of the route can name, and
// an agent's token naming its own session: neither copy asks.
func TestADaemonsRolePublishUnderItsOwnSessionAsksForReceipts(t *testing.T) {
	t.Parallel()
	rig := newBrokerRig(t)
	const (
		daemonToken = "access-token-of-the-receipt-daemon"
		agentToken  = "access-token-of-a-receipt-agent"
		agent       = "ses_receipt_route_agent"
	)
	rig.broker.Says(daemonToken, daemonAnswer("EXAMPLE", "ada@example.com", rig.caller.JKT()))
	rig.broker.Says(agentToken, sessionAnswer(agent, "ada@example.com", rig.caller.JKT()))
	for _, row := range []struct {
		name, token, sender, role string
		asks                      bool
	}{
		{"case: the daemon's token under its own session", daemonToken, receiptDaemon, "receipt-route-daemon", true},
		{"control: the shared bearer naming the daemon's session", "", receiptDaemon, "receipt-route-bearer", false},
		{"control: an agent's token under its own session", agentToken, agent, "receipt-route-agent", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			body := messageJSON(t, map[string]any{"topic": contracts.RoleTopicPrefix + row.role,
				"message": "a role message nobody holds the role of", "source_session": row.sender}, nil)
			recorder := publishForReceipts(t, rig, row.token, body)
			if recorder.Code != http.StatusAccepted {
				t.Fatalf("publish to role %s: status %d, body %s; want 202 kept", row.role, recorder.Code, recorder.Body.String())
			}
			kept, err := rig.deps.client.JS().GetLastMsg(bus.Stream, bus.KeptRoleSubject(row.role))
			if err != nil {
				t.Fatalf("read role %s's kept copy: %v", row.role, err)
			}
			if got := kept.Header.Get(receiptsWire) == "true"; got != row.asks {
				t.Fatalf("role %s's kept copy asks for receipts %v (headers %v), want %v", row.role, got, kept.Header, row.asks)
			}
		})
	}
}

// TestADaemonsRolePublishToALiveHolderOwesItsReceiptInTheForward: a Legion daemon's notice core ends
// a notice at the receipt its recipient's session sends once it takes the message, so the publish
// route's forward to a live holder must carry the receipt it owes in its headers: the relay that
// hands the frame to the holder's session reads it there (bus.KeepOf, sessionRelays) and stores it
// on the daemon's report subject at the session's done, which the relay receipt tests show for a
// frame that carries one. The receipt is named for the role and the forward's own Nats-Msg-Id, so
// the stream holds one per message and holder, and it carries the key the daemon gave the message,
// which the notice core maps it back by. The controls owe none: the shared bearer naming the
// daemon's session and an agent's token naming its own session ask for no receipts
// (daemonSendsAsItself), and the daemon's publish with keep false is one the route never keeps for
// the role's next holder, so no dead letter or receipt is owed for it.
func TestADaemonsRolePublishToALiveHolderOwesItsReceiptInTheForward(t *testing.T) {
	t.Parallel()
	rig := newBrokerRig(t)
	// A forward to a live holder first reads the route's own confirmation record
	// (roleSend.settledBeforeForward), which main wires and the broker rig leaves out.
	rig.deps.confirmed = newConfirmedRecord(t)
	const (
		daemonToken = "access-token-of-the-live-receipt-daemon"
		agentToken  = "access-token-of-a-live-receipt-agent"
		agent       = "ses_live_receipt_route_agent"
	)
	rig.broker.Says(daemonToken, daemonAnswer("EXAMPLE", "ada@example.com", rig.caller.JKT()))
	rig.broker.Says(agentToken, sessionAnswer(agent, "ada@example.com", rig.caller.JKT()))
	keepNone := false
	// Each row has a key of its own, so no row's send reads as a repeat of another's.
	for _, row := range []struct {
		name, token, sender, role, holder, key string
		keep                                   *bool
		owes                                   bool
	}{
		{"case: the daemon's token under its own session", daemonToken, receiptDaemon, "live-receipt-daemon", "ses_live_receipt_daemon_holder", "legion-outbox:41", nil, true},
		{"control: the shared bearer naming the daemon's session", "", receiptDaemon, "live-receipt-bearer", "ses_live_receipt_bearer_holder", "legion-outbox:42", nil, false},
		{"control: an agent's token under its own session", agentToken, agent, "live-receipt-agent", "ses_live_receipt_agent_holder", "legion-outbox:43", nil, false},
		{"control: the daemon's token with keep false", daemonToken, receiptDaemon, "live-receipt-unkept", "ses_live_receipt_unkept_holder", "legion-outbox:44", &keepNone, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			claimRoleFor(t, rig.deps.registry, rig.deps.sessions, row.holder, row.role, nil)
			fields := map[string]any{"topic": contracts.RoleTopicPrefix + row.role,
				"message": "a role message its live holder takes", "source_session": row.sender, "idempotency_key": row.key}
			if row.keep != nil {
				fields["keep"] = *row.keep
			}
			body := messageJSON(t, fields, nil)
			recorder := publishForReceipts(t, rig, row.token, body)
			if recorder.Code != http.StatusOK {
				t.Fatalf("publish to role %s held by %s: status %d, body %s; want 200 forwarded", row.role, row.holder, recorder.Code, recorder.Body.String())
			}
			forward, err := rig.deps.client.JS().GetLastMsg(bus.Stream, contracts.LegacyAgentSubject(row.holder))
			if err != nil {
				t.Fatalf("read the forward on %s's agent subject: %v", row.holder, err)
			}
			msgID := forward.Header.Get(natsgo.MsgIdHdr)
			if msgID == "" {
				t.Fatalf("the forward to %s carries no Nats-Msg-Id (headers %v)", row.holder, forward.Header)
			}
			want := bus.KeptReceipt{}
			if row.owes {
				want = bus.KeptReceipt{ID: receiptKeyPrefix + row.role + "." + msgID, Key: row.key, Role: row.role}
			}
			if got := bus.KeepOf(forward.Header).Receipt; got != want {
				t.Fatalf("the forward to %s owes the receipt %+v (headers %v), want %+v", row.holder, got, forward.Header, want)
			}
		})
	}
}

// publishForReceipts sends body to the publish route on rig's broker-token listener, under the
// broker token token, or under the shared bearer when token is empty: the bearer any caller of the
// route can present, which a row uses to name a daemon's session without the daemon's token.
func publishForReceipts(t *testing.T, rig *brokerRig, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	var request *http.Request
	if token != "" {
		request = brokerTokenRequest(t, rig.caller, http.MethodPost, "/v1/messages/publish", token, body)
	} else {
		request = httptest.NewRequest(http.MethodPost, "/v1/messages/publish", strings.NewReader(body))
		request.Host = "127.0.0.1:9020"
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer "+listenerTestToken)
	}
	recorder := httptest.NewRecorder()
	rig.handler.ServeHTTP(recorder, request)
	return recorder
}
