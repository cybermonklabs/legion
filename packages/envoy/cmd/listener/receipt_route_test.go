package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
)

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

func TestADaemonsRolePublishToALiveHolderOwesItsReceiptInTheForward(t *testing.T) {
	t.Parallel()
	rig := newBrokerRig(t)
	rig.deps.confirmed = newConfirmedRecord(t)
	const (
		daemonToken = "access-token-of-the-live-receipt-daemon"
		agentToken  = "access-token-of-a-live-receipt-agent"
		agent       = "ses_live_receipt_route_agent"
	)
	rig.broker.Says(daemonToken, daemonAnswer("EXAMPLE", "ada@example.com", rig.caller.JKT()))
	rig.broker.Says(agentToken, sessionAnswer(agent, "ada@example.com", rig.caller.JKT()))
	keepNone := false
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
			if got := bus.KeepOf(forward.Subject, forward.Header).Receipt; got != want {
				t.Fatalf("the forward to %s owes the receipt %+v (headers %v), want %+v", row.holder, got, forward.Header, want)
			}
		})
	}
}

func checkKeptDaemonOutboxReceiptDoesNotNameAWorkerSender(t *testing.T) {
	t.Helper()
	rig := newBrokerRig(t)
	rig.deps.confirmed = newConfirmedRecord(t)
	url := testnats.URL(t)
	const daemon, unrelated, person = "receipt-daemon-access", "receipt-other-access", "receipt-person-access"
	rig.broker.Says(daemon, daemonAnswer("EXAMPLE", "ada@example.com", rig.caller.JKT()))
	rig.broker.Says(unrelated, daemonAnswer("OTHER", "ada@example.com", rig.caller.JKT()))
	rig.broker.Says(person, sessionAnswer("ses_person", "ada@example.com", rig.caller.JKT()))
	for _, row := range []struct {
		name, token, role, source, key string
		keep                           bool
		status                         int
		project                        string
	}{
		{"kept", daemon, "legion-example-example-51-implementer", "", "legion-outbox:51", true, http.StatusOK, "EXAMPLE"},
		{"no keep", daemon, "legion-example-example-52-implementer", "", "legion-outbox:52", false, http.StatusOK, ""},
		{"unreserved key", daemon, "legion-example-example-53-implementer", "", "a-user-key", true, http.StatusOK, ""},
		{"bearer", "", "legion-example-example-54-implementer", "", "legion-outbox:54", true, http.StatusOK, ""},
		{"unrelated daemon", unrelated, "legion-example-example-55-implementer", "", "legion-outbox:55", true, http.StatusOK, ""},
		{"wrong project", daemon, "legion-other-other-56-implementer", "", "legion-outbox:56", true, http.StatusOK, ""},
		{"another source", daemon, "legion-example-example-57-implementer", "legion-daemon:OTHER", "legion-outbox:57", true, http.StatusForbidden, ""},
		{"person", person, "legion-example-example-58-implementer", "", "legion-outbox:58", true, http.StatusOK, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			holder := "ses_receipt_" + row.role
			claimRoleFor(t, rig.deps.registry, rig.deps.sessions, holder, row.role, nil)
			var receiver *sessionStandIn
			if row.project != "" {
				receiver = startReceiptRouteHolder(t, rig, url, holder)
			}
			recorder := publishForReceipts(t, rig, row.token, messageJSON(t, map[string]any{
				"topic":          contracts.RoleTopicPrefix + row.role,
				"message":        "A notice to this holder only.",
				"dedupe_key":     row.key,
				"keep":           row.keep,
				"source_session": row.source,
			}, nil))
			if recorder.Code != row.status {
				t.Fatalf("publish answered %d %s, want %d", recorder.Code, recorder.Body, row.status)
			}
			stored, err := rig.deps.client.JS().GetLastMsg(bus.Stream, contracts.LegacyAgentSubject(holder))
			if row.status == http.StatusForbidden {
				if !errors.Is(err, natsgo.ErrMsgNotFound) {
					t.Fatalf("the refused request stored a forward: %v, %v", stored, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var frame contracts.Envelope
			if err := json.Unmarshal(stored.Data, &frame); err != nil || frame.Source != "agent" || frame.SourceSession != "" {
				t.Fatalf("the worker did not receive the original anonymous frame: %+v (%v)", frame, err)
			}
			receipt := bus.KeepOf(stored.Subject, stored.Header).Receipt
			if receipt.Project != row.project || (receipt.ID != "") != (row.project != "") {
				t.Fatalf("receipt header %+v; want only the proved project %q", receipt, row.project)
			}
			if receiver == nil {
				return
			}
			var published contracts.Envelope
			if err := json.Unmarshal(recorder.Body.Bytes(), &published); err != nil || published.EventID == "" || frame.EventID != published.EventID {
				t.Fatalf("publish answered %s (%v), want the recorded event %s", recorder.Body, err, frame.EventID)
			}
			taken := receiver.receive(t, 1)[0]
			if taken.seq != stored.Sequence || taken.item.EventID != frame.EventID || taken.item.Source != "agent" || taken.item.SourceSession != "" {
				t.Fatalf("holder %s received %+v at %d, want anonymous event %s at %d", holder, taken.item, taken.seq, frame.EventID, stored.Sequence)
			}
			const subject = "notifications.legion.EXAMPLE.reports"
			if reports := reportsOn(t, rig.deps.client, subject); len(reports) != 0 {
				t.Fatalf("the stream holds %+v on %s before the holder answered done, want none", reports, subject)
			}
			receiver.reply(taken, bus.RelayReplyDone)
			awaitAcked(t, rig.deps.consumers.consumers, holder, taken.seq)
			reports := reportsOn(t, rig.deps.client, subject)
			if len(reports) != 1 {
				t.Fatalf("after the holder answered done, stored %d receipts on %s, want one: %+v", len(reports), subject, reports)
			}
			answer := reports[0]
			if answer.Source != "envoy" || answer.SourceSession != "" || answer.Topic != subject || answer.DedupeKey != receipt.ID ||
				answer.SourceEventID != published.EventID || answer.SourceDedupeKey != row.key ||
				!strings.Contains(answer.Payload, "Session "+holder+", which holds role "+row.role+", took ") {
				t.Fatalf("stored receipt %+v, want %s on %s for event %s, key %s and holder %s", answer, receipt.ID, subject, published.EventID, row.key, holder)
			}
		})
	}
}

func startReceiptRouteHolder(t *testing.T, rig *brokerRig, url, holder string) *sessionStandIn {
	t.Helper()
	config := *rig.deps.delivery
	config.machineID = "test-machine"
	relays, err := startSessionRelays(rig.deps.consumers, config, &bindEvidenceHolder{})
	if err != nil {
		t.Fatalf("start the role holder's session relay: %v", err)
	}
	t.Cleanup(func() {
		testwait.Returns(t, "the receipt test's session relay to stop", func() { relays.stop(testwait.Context(t)) })
	})
	relays.receiptWait = untilGiveUp(t)
	relays.setOwned(endlessTerm())
	receiver := startSessionStandIn(t, url, holder, nil)
	answer := rig.call(t, rig.open, http.MethodPost, "", "/v1/interests/subscribe", consumerRegistration(holder, "receipt-route"))
	var registration subscribeAnswer
	if err := json.Unmarshal(answer.Body.Bytes(), &registration); err != nil || answer.Code != http.StatusOK || registration.Delivery == nil || registration.Delivery.Mode != "consumer" {
		t.Fatalf("register the role holder: %d %s (%v), want 200 with consumer delivery", answer.Code, answer.Body.String(), err)
	}
	return receiver
}

func TestVacantDaemonOutboxStillRefusesAndWakesWithoutKeeping(t *testing.T) {
	t.Parallel()
	rig := newBrokerRig(t)
	const token, role = "receipt-daemon-vacant", "legion-example-example-59-implementer"
	rig.broker.Says(token, daemonAnswer("EXAMPLE", "ada@example.com", rig.caller.JKT()))
	wakes := reportWakes(t, rig.deps)
	recorder := publishForReceipts(t, rig, token, messageJSON(t, map[string]any{
		"topic": contracts.RoleTopicPrefix + role, "message": "A vacant role notice.", "dedupe_key": "legion-outbox:59", "keep": true,
	}, nil))
	if recorder.Code != http.StatusNotFound || !strings.Contains(recorder.Body.String(), "names no source_session") {
		t.Fatalf("the unheld publish took a different ownership path: %d %s", recorder.Code, recorder.Body)
	}
	if msg, err := rig.deps.client.JS().GetLastMsg(bus.Stream, bus.KeptRoleSubject(role)); !errors.Is(err, natsgo.ErrMsgNotFound) {
		t.Fatalf("the unheld role unexpectedly stored the notice: %v %v", msg, err)
	}
	awaitWake(t, wakes, wakeKindRole, role)
}

func publishForReceipts(t *testing.T, rig *brokerRig, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	if token != "" {
		return rig.send(t, token, "/v1/messages/publish", body)
	}
	return publishAs(rig.daemon, []byte(body), "Bearer "+listenerTestToken)
}
