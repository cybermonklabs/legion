package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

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
			var request *http.Request
			if row.token != "" {
				request = brokerTokenRequest(t, rig.caller, http.MethodPost, "/v1/messages/publish", row.token, body)
			} else {
				request = httptest.NewRequest(http.MethodPost, "/v1/messages/publish", strings.NewReader(body))
				request.Host = "127.0.0.1:9020"
				request.Header.Set("Content-Type", "application/json")
				request.Header.Set("Authorization", "Bearer "+listenerTestToken)
			}
			recorder := httptest.NewRecorder()
			rig.handler.ServeHTTP(recorder, request)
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

// TestADaemonsRolePublishUnderItsOwnSessionMayAskAKeepTime: the publish route takes keep_for, the
// keep time of a role message's kept copy, from Dispatch's principal and from a Legion daemon's
// publish on its own broker token naming its own session (daemonPublishesAsItself), whose notice
// core asks Envoy to keep each publish for the time left of its keep. The daemon's copy is kept
// on the lane of that keep time and stays the daemon's own: it asks for receipts, and its end is
// told to the daemon (bus.KeptCopySession), not to Dispatch. Every other caller's keep_for is
// refused 403 capability_refused, as before: an agent's token under its own session, the daemon's
// token naming a session not its own, and the shared bearer naming the daemon's session. A
// daemon's keep time takes no source dispatch, which stays Dispatch's alone: 400.
func TestADaemonsRolePublishUnderItsOwnSessionMayAskAKeepTime(t *testing.T) {
	t.Parallel()
	rig := newBrokerRig(t)
	const (
		daemonToken = "access-token-of-the-keep-daemon"
		agentToken  = "access-token-of-a-keep-agent"
		agent       = "ses_keep_route_agent"
	)
	rig.broker.Says(daemonToken, daemonAnswer("EXAMPLE", "ada@example.com", rig.caller.JKT()))
	rig.broker.Says(agentToken, sessionAnswer(agent, "ada@example.com", rig.caller.JKT()))
	for _, row := range []struct {
		name, token, sender, role, source string
		status                            int
	}{
		{"case: the daemon's token under its own session", daemonToken, receiptDaemon, "keep-route-daemon", "", http.StatusAccepted},
		{"control: an agent's token under its own session", agentToken, agent, "keep-route-agent", "", http.StatusForbidden},
		{"control: the daemon's token naming another session", daemonToken, agent, "keep-route-other", "", http.StatusForbidden},
		{"control: the shared bearer naming the daemon's session", "", receiptDaemon, "keep-route-bearer", "", http.StatusForbidden},
		{"control: the daemon's own publish under source dispatch", daemonToken, receiptDaemon, "keep-route-source", "dispatch", http.StatusBadRequest},
	} {
		t.Run(row.name, func(t *testing.T) {
			fields := map[string]any{"topic": contracts.RoleTopicPrefix + row.role,
				"message": "a notice kept for the time left of its keep", "source_session": row.sender, "keep_for": "59m"}
			if row.source != "" {
				fields["source"] = row.source
			}
			body := messageJSON(t, fields, nil)
			var request *http.Request
			if row.token != "" {
				request = brokerTokenRequest(t, rig.caller, http.MethodPost, "/v1/messages/publish", row.token, body)
			} else {
				request = httptest.NewRequest(http.MethodPost, "/v1/messages/publish", strings.NewReader(body))
				request.Host = "127.0.0.1:9020"
				request.Header.Set("Content-Type", "application/json")
				request.Header.Set("Authorization", "Bearer "+listenerTestToken)
			}
			recorder := httptest.NewRecorder()
			rig.handler.ServeHTTP(recorder, request)
			if recorder.Code != row.status {
				t.Fatalf("publish with keep_for to role %s: status %d, body %s; want %d", row.role, recorder.Code, recorder.Body.String(), row.status)
			}
			if row.status != http.StatusAccepted {
				return
			}
			kept, err := rig.deps.client.JS().GetLastMsg(bus.Stream, bus.KeptRoleForSubject(59*time.Minute, row.role))
			if err != nil {
				t.Fatalf("read role %s's kept copy on its 59-minute lane: %v", row.role, err)
			}
			keep := bus.KeepOf(kept.Header)
			if keep.For != 59*time.Minute || !keep.Receipts {
				t.Fatalf("role %s's kept copy keeps %+v (headers %v), want 59m asking for receipts", row.role, keep, kept.Header)
			}
			var item contracts.Envelope
			if err := json.Unmarshal(kept.Data, &item); err != nil {
				t.Fatalf("decode role %s's kept copy: %v", row.role, err)
			}
			if kind := bus.ClassifyKeptCopyFor(item, keep); kind != bus.KeptCopySession {
				t.Fatalf("role %s's kept copy is of kind %v, want the daemon's own (KeptCopySession), whose end is told to the daemon", row.role, kind)
			}
		})
	}
}
