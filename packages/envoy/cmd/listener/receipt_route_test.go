package main

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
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
		bounded, owes, move                    bool
		relayOffset                            time.Duration
	}{
		{"kept daemon notice", daemonToken, receiptDaemon, "live-receipt-daemon", "ses_live_receipt_daemon_holder", "legion-outbox:41", nil, false, true, true, 0},
		{"shared bearer naming the daemon session", "", receiptDaemon, "live-receipt-bearer", "ses_live_receipt_bearer_holder", "legion-outbox:42", nil, false, false, false, 0},
		{"agent under its own session", agentToken, agent, "live-receipt-agent", "ses_live_receipt_agent_holder", "legion-outbox:43", nil, false, false, false, 0},
		{"daemon with keep false", daemonToken, receiptDaemon, "live-receipt-unkept", "ses_live_receipt_unkept_holder", "legion-outbox:44", &keepNone, false, false, false, 0},
		{"bounded live-only daemon ask", daemonToken, receiptDaemon, "legion-example-example-1-implementer", "ses_live_receipt_bounded_holder", "legion-outbox:45", &keepNone, true, true, true, 0},
		{"bounded forward expires for its original holder", daemonToken, receiptDaemon, "legion-example-example-3-implementer", "ses_live_receipt_expired_holder", "legion-outbox:47", &keepNone, true, true, false, 0},
		{"bounded forward is not copied when its role moves before the deadline", daemonToken, receiptDaemon, "legion-example-example-9-implementer", "ses_early_takeover_holder", "legion-outbox:49", &keepNone, true, true, true, -10 * time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			claimRoleFor(t, rig.deps.registry, rig.deps.sessions, row.holder, row.role, nil)
			fields := map[string]any{"topic": contracts.RoleTopicPrefix + row.role,
				"message": "a role message its live holder takes", "source_session": row.sender, "idempotency_key": row.key}
			if row.keep != nil {
				fields["keep"] = *row.keep
			}
			bound := time.Now().Add(20 * time.Second).Truncate(time.Millisecond)
			if row.bounded {
				fields["connected_only"] = true
				fields["take_before"] = bound.UnixMilli()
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
				if row.bounded {
					msgID = "bounded:" + strconv.FormatInt(bound.UnixMilli(), 10) + ":" + msgID
				}
				want = bus.KeptReceipt{ID: "envoy.receipt." + row.role + "." + msgID, Key: row.key, Role: row.role}
			}
			if got := bus.KeepOf(forward.Header).Receipt; got != want {
				t.Errorf("the forward to %s owes the receipt %+v (headers %v), want %+v", row.holder, got, forward.Header, want)
			}
			if row.bounded {
				if got := bus.RoleTakeBefore(forward.Header); got != bound.UnixMilli() {
					t.Errorf("the stored forward's deadline is %d, want %d", got, bound.UnixMilli())
				}
				fields["take_before"] = time.Now().UnixMilli()
				fields["idempotency_key"] = row.key + "-expired"
				if expired := publishForReceipts(t, rig, row.token, messageJSON(t, fields, nil)); expired.Code != http.StatusGatewayTimeout {
					t.Errorf("a new publish at its deadline returned %d %s; want no forward", expired.Code, expired.Body.String())
				}
			}
			switch {
			case row.bounded:
				requireForwardEnd(t, rig, row.holder, row.role, forward.Sequence, bound.Add(row.relayOffset), row.move, 0)
			case row.move:
				requireForwardEnd(t, rig, row.holder, row.role, forward.Sequence, bound, row.move, 1)
			}
		})
	}
}

func TestABoundedRoleForwardDoesNotWakeItsFormerSession(t *testing.T) {
	t.Parallel()
	for _, bounded := range []bool{false, true} {
		name := "ordinary kept notice wakes"
		if bounded {
			name = "bounded forward does not wake"
		}
		t.Run(name, func(t *testing.T) {
			rig := newBrokerRig(t)
			rig.deps.confirmed = newConfirmedRecord(t)
			const token, role, holder = "access-token-of-wake-test-daemon", "legion-example-example-2-implementer", "ses_wake_after_role_forward"
			rig.broker.Says(token, daemonAnswer("EXAMPLE", "ada@example.com", rig.caller.JKT()))
			client := rig.deps.client
			reporter := newWakeReporter(t.Context(), client)
			rig.deps.wakes = reporter
			wakes := agentWakeProbe(t, listenerDeliveryHarness{client: client})
			claimRoleFor(t, rig.deps.registry, rig.deps.sessions, holder, role, nil)
			fields := map[string]any{"topic": contracts.RoleTopicPrefix + role,
				"message": "an unread role forward", "source_session": receiptDaemon, "idempotency_key": "legion-outbox:46", "keep": !bounded}
			if bounded {
				fields["connected_only"] = true
				fields["take_before"] = time.Now().Add(time.Minute).UnixMilli()
			}
			answer := publishForReceipts(t, rig, token, messageJSON(t, fields, nil))
			if answer.Code != http.StatusOK {
				t.Fatalf("publish to live holder: %d %s", answer.Code, answer.Body.String())
			}
			subject := contracts.LegacyAgentSubject(holder)
			forward, err := client.JS().GetLastMsg(bus.Stream, subject)
			if err != nil {
				t.Fatalf("read the forward: %v", err)
			}
			requireNoWake(t, reporter, wakes, wakeKindRole, role)
			requireNoWake(t, reporter, wakes, wakeKindAgent, holder)

			wakes = agentWakeProbe(t, listenerDeliveryHarness{client: client})
			if err := rig.deps.sessions.Delete(testwait.Context(t), holder); err != nil {
				t.Fatalf("delete the former holder's registration: %v", err)
			}
			harness := newListenerDeliveryHarnessOn(t, client)
			cfg := harness.config
			cfg.unplaceableRetryWindow = -1
			acks := watchHarnessAcks(t)
			inbox := natsgo.NewInbox()
			sub, err := client.Conn.Subscribe(inbox, jetStreamDeliveryHandler(cfg))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = sub.Unsubscribe() })
			if err := client.Conn.FlushWithContext(testwait.Context(t)); err != nil {
				t.Fatal(err)
			}
			const durable = "shared-wake-after-role-forward"
			consumer := natsgo.ConsumerConfig{Durable: durable, DeliverSubject: inbox}
			applyListenerConsumerPolicy(&consumer, []string{subject})
			if _, err := client.JS().AddConsumer(bus.Stream, &consumer); err != nil {
				t.Fatalf("bind the shared listener to the stored forward: %v", err)
			}
			if ack := acks.answer(t, durable, forward.Sequence, 1); !ack.acknowledged() {
				t.Fatalf("the shared durable answered %s, want the original forward acknowledged", ack)
			}
			if bounded {
				requireNoWake(t, reporter, wakes, wakeKindAgent, holder)
			} else {
				awaitWake(t, wakes, wakeKindAgent, holder)
			}
		})
	}
}

func requireForwardEnd(t *testing.T, rig *brokerRig, holder, role string, seq uint64, at time.Time, move bool, want int) {
	t.Helper()
	ctx := testwait.Context(t)
	client := rig.deps.client
	subject := contracts.LegacyAgentSubject(holder)
	consumers := rig.deps.consumers.consumers
	start, err := consumers.Ensure(ctx, holder, []string{subject}, seq)
	if err != nil {
		t.Fatalf("open the previous holder's consumer: %v", err)
	}
	if move {
		claimRoleFor(t, rig.deps.registry, rig.deps.sessions, holder+"_next", role, nil)
	}
	pull, err := consumers.Pull(ctx, holder, start.Name)
	if err != nil {
		t.Fatalf("pull the previous holder's forward: %v", err)
	}
	msg, err := pull.Next(ctx)
	pull.Stop()
	if err != nil || msg.StreamSeq != seq {
		t.Fatalf("the previous holder's consumer delivered %d (%v), want %d", msg.StreamSeq, err, seq)
	}
	relays := &sessionRelays{cfg: *rig.deps.delivery, logger: rig.deps.delivery.logger, clock: clocktest.New(at)}
	if result := relays.takeOverFrame(ctx, holder, msg, nil); !result.handled || !result.ended {
		t.Fatalf("the relay did not end the forward at %s: %+v", at, result)
	}
	if got := len(storedEnvelopes(t, client, bus.KeptRoleSubject(role))); got != want {
		t.Errorf("the takeover stored %d copies for role %s at %s, want %d", got, role, at, want)
	}
}

func publishForReceipts(t *testing.T, rig *brokerRig, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	if token != "" {
		return rig.send(t, token, "/v1/messages/publish", body)
	}
	return publishAs(rig.daemon, []byte(body), "Bearer "+listenerTestToken)
}
