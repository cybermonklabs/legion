package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	// originWire is spelled out as another release's listener and relay read it.
	originWire    = "Envoy-Origin-Subject"
	originProject = "ORIGIN"
	// originForged and originCaller name no subject a row's message was first published on.
	originForged    = "notifications.github.forged"
	originCaller    = "envoy.roles.v1.send.dispatch.ses_origin_caller"
	originPrincipal = "system:serviceaccount:dispatch:origin-dispatch"
)

func originsOf(t *testing.T, client *bus.Client, subject, eventID string) []string {
	t.Helper()
	ctx := testwait.Context(t)
	seq := testwait.Until(t, fmt.Sprintf("event %s on %s", eventID, subject), func() (uint64, bool) {
		messages, err := readStoredFrom(ctx, client, subject, 1)
		if err != nil {
			t.Fatalf("read what the stream holds on %s: %v", subject, err)
		}
		for _, message := range messages {
			var item contracts.Envelope
			if json.Unmarshal(message.Data, &item) == nil && item.EventID == eventID {
				return message.Sequence, true
			}
		}
		return 0, false
	})
	raw, err := client.JS().GetMsg(bus.Stream, seq)
	if err != nil {
		t.Fatalf("read the message at %d on %s: %v", seq, subject, err)
	}
	return raw.Header[originWire]
}

func requireOrigin(t *testing.T, what string, got []string, want string) {
	t.Helper()
	if !reflect.DeepEqual(got, []string{want}) {
		t.Errorf("%s carries Envoy-Origin-Subject %q, want [%s] alone", what, got, want)
	}
}

func publishOnLane(t *testing.T, conn *natsgo.Conn, subject, topic, origin, message string) contracts.Envelope {
	t.Helper()
	item := newEnvelope("agent", topic, message)
	data, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.PublishMsg(&natsgo.Msg{Subject: subject, Header: natsgo.Header{originWire: {origin}}, Data: data}); err != nil {
		t.Fatalf("publish a role message on %s: %v", subject, err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the role message on %s: %v", subject, err)
	}
	return item
}

type originAnswer struct {
	EventID string `json:"event_id"`
	Kept    bool   `json:"kept"`
}

func postWithCallersOrigin(t *testing.T, mux http.Handler, request *http.Request, status int) originAnswer {
	t.Helper()
	request.Header.Set(originWire, originCaller)
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, request)
	var answer originAnswer
	if recorder.Code != status || json.Unmarshal(recorder.Body.Bytes(), &answer) != nil || answer.EventID == "" {
		t.Fatalf("%s %s: status %d, body %s; want %d naming its event", request.Method, request.URL.Path, recorder.Code, recorder.Body.String(), status)
	}
	return answer
}

func publishBody(t *testing.T, role, message string) string {
	t.Helper()
	body, err := json.Marshal(roleMessage(role, crashSender, message))
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func TestEachListenerForwardNamesTheSubjectItsMessageWasFirstPublishedOn(t *testing.T) {
	t.Parallel()
	t.Run("the stale role forward keeps its arrival subject after resolving again", func(t *testing.T) {
		t.Parallel()
		harness := newListenerDeliveryHarness(t)
		const role, holder = "origin-stale-forward", "ses_origin_stale_holder"
		const arrival = "notifications.role.ORIGIN.arrival"
		claimRoleWith(t, harness, holder, role, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true})
		item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "origin-stale-forward")
		forward, ok := resolveRoleForward(harness.config, item, arrival)
		if !ok {
			t.Fatal("the role's live holder was not resolved")
		}
		forward.resolvedAt = harness.config.now().Add(-roles.ForwardFenceAge)
		forwarder := newRoleForwarder(harness.config)
		forwarder.enqueue(forward)
		if !forwarder.wait(testwait.Context(t)) {
			t.Fatal("the refreshed forward did not settle")
		}
		requireOrigin(t, "the refreshed role forward", originsOf(t, harness.client, contracts.LegacyAgentSubject(holder), item.EventID), arrival)
	})

	t.Run("the successor hand-over of a copy already forwarded once", func(t *testing.T) {
		t.Parallel()
		rig := newCopiesRig(t)
		const role, previous, successor = "origin-forwarded-handover", "ses_origin_forwarded_previous", "ses_origin_forwarded_successor"
		const origin = "notifications.envoy.notice.PRIV.ses_origin_first"
		old := rig.startHolder(t, previous)
		rig.claim(t, previous, role, false)
		item := listenerTestEnvelope(contracts.LegacyAgentSubject(previous), "origin-forwarded-handover")
		item.Source = "envoy"
		if _, err := rig.harness.client.PublishStoredAckKeptFor(context.Background(), item.Topic, item, item.DedupeKey, bus.ForwardKeep(origin, bus.Keep{})); err != nil {
			t.Fatalf("store the first forward: %v", err)
		}
		receiveFrames(t, old, 1)
		rig.crash(t, previous, old)
		rig.sessionClock.advance(session.LiveWindow + 30*time.Second)
		taker := rig.startTaker(t, successor)
		rig.claimReplacing(t, successor, role, previous, "")
		rig.watch(t, taker, successor, role, item.EventID)
		requireOrigin(t, "the successor's copy of the earlier forward", originsOf(t, rig.harness.client, contracts.LegacyAgentSubject(successor), item.EventID), origin)
	})

	t.Run("the role lane's forward of a message published on its role subject", func(t *testing.T) {
		t.Parallel()
		rig := newCrashRig(t)
		role, holder := originProject+".lane-held", "ses_origin_lane_holder"
		rig.gone(holder)
		rig.claim(rig.away, holder, role)
		subject := contracts.RoleTopicPrefix + role
		item := publishOnLane(t, rig.lane, subject, subject, originForged, "a role message its holder is forwarded")
		requireOrigin(t, "the role lane's forward to "+holder, originsOf(t, rig.harness.client, contracts.LegacyAgentSubject(holder), item.EventID), subject)
	})

	t.Run("the role lane's keep of a message to a role nobody holds", func(t *testing.T) {
		t.Parallel()
		rig := newCrashRig(t)
		role := originProject + ".lane-unheld"
		subject := contracts.RoleTopicPrefix + role
		item := publishOnLane(t, rig.lane, subject, subject, originForged, "a role message nobody holds the role of")
		requireOrigin(t, "the role lane's kept copy", originsOf(t, rig.harness.client, bus.KeptRoleSubject(role), item.EventID), subject)
	})

	t.Run("the role lane's forward and keep of a message whose topic names another role", func(t *testing.T) {
		t.Parallel()
		rig := newCrashRig(t)
		arrival := contracts.RoleTopicPrefix + originProject + ".lane-arrival"
		held, unheld, holder := originProject+".lane-named-held", originProject+".lane-named-unheld", "ses_origin_named_holder"
		rig.gone(holder)
		rig.claim(rig.away, holder, held)
		toHeld := publishOnLane(t, rig.lane, arrival, contracts.RoleTopicPrefix+held, originForged, "a message naming a held role")
		requireOrigin(t, "the forward to "+holder+", the holder of the role the topic names",
			originsOf(t, rig.harness.client, contracts.LegacyAgentSubject(holder), toHeld.EventID), arrival)
		toUnheld := publishOnLane(t, rig.lane, arrival, contracts.RoleTopicPrefix+unheld, originForged, "a message naming an unheld role")
		requireOrigin(t, "the kept copy on the lane of the role the topic names",
			originsOf(t, rig.harness.client, bus.KeptRoleSubject(unheld), toUnheld.EventID), arrival)
	})

	t.Run("the publish route's forward", func(t *testing.T) {
		t.Parallel()
		rig := newCrashRig(t)
		role, holder := originProject+".route-held", "ses_origin_route_holder"
		rig.gone(holder)
		rig.claim(rig.away, holder, role)
		answer := postWithCallersOrigin(t, rig.mux, postJSON("/v1/messages/publish", publishBody(t, role, "a publish its holder is forwarded")), http.StatusOK)
		requireOrigin(t, "the publish route's forward to "+holder,
			originsOf(t, rig.harness.client, contracts.LegacyAgentSubject(holder), answer.EventID), contracts.RoleTopicPrefix+role)
	})

	t.Run("the publish route's keep", func(t *testing.T) {
		t.Parallel()
		rig := newCrashRig(t)
		role := originProject + ".route-unheld"
		answer := postWithCallersOrigin(t, rig.mux, postJSON("/v1/messages/publish", publishBody(t, role, "a publish nobody holds the role of")), http.StatusAccepted)
		requireOrigin(t, "the publish route's kept copy",
			originsOf(t, rig.harness.client, bus.KeptRoleSubject(role), answer.EventID), contracts.RoleTopicPrefix+role)
	})

	t.Run("the send route's role keep", func(t *testing.T) {
		t.Parallel()
		rig := newCrashRig(t)
		useDispatchPrincipal(rig.deps, originPrincipal)
		const role, holder, target = "origin-send", "ses_origin_send_holder", "ses_origin_send_target"
		rig.gone(holder)
		rig.claim(rig.away, holder, role)
		request := postJSON("/v1/messages/send", messageJSON(t, map[string]any{
			"target_session": target, "source": "dispatch", "message": "a send marked with a role its target does not hold",
			"idempotency_key": uuid.NewString(), "role": role,
		}, nil))
		request = request.WithContext(withVerifiedPrincipal(request.Context(), originPrincipal))
		answer := postWithCallersOrigin(t, rig.mux, request, http.StatusAccepted)
		stored := contracts.LegacyAgentSubject(target)
		requireOrigin(t, "the send route's kept copy", originsOf(t, rig.harness.client, bus.KeptRoleSubject(role), answer.EventID), stored)
		requireOrigin(t, "the drain's forward of it to "+holder, originsOf(t, rig.harness.client, contracts.LegacyAgentSubject(holder), answer.EventID), stored)
	})

	t.Run("the forward retry", func(t *testing.T) {
		t.Parallel()
		rig, _ := newLateForwardRig(t)
		const a, b, role = "ses_origin_retry_a", "ses_origin_retry_b", "origin-retry"
		withdrawn := withdrawLateForwardTo(t, rig, a, b, role, "a publish whose late forward was withdrawn")
		requireOrigin(t, "the forward to "+b+" past the frame withdrawn from "+a,
			originsOf(t, rig.harness.client, contracts.LegacyAgentSubject(b), withdrawn.eventID), contracts.RoleTopicPrefix+role)
	})

	t.Run("the kept lane's drain", func(t *testing.T) {
		t.Parallel()
		rig := newCrashRig(t)
		role, holder := originProject+".drain", "ses_origin_drain_holder"
		subject, lane := contracts.RoleTopicPrefix+role, bus.KeptRoleSubject(role)
		kept := publishOnLane(t, rig.lane, subject, subject, originForged, "a role message the role lane kept")
		requireOrigin(t, "the role lane's kept copy", originsOf(t, rig.harness.client, lane, kept.EventID), subject)
		// Dispatch's outbox keeps its copy under a message id and nothing else
		// (internal/dispatch/outbox, roleForward.keep).
		noOrigin := listenerTestEnvelope(subject, "dispatch-origin-drain")
		if err := rig.harness.client.PublishStoredAs(rig.ctx, lane, noOrigin, bus.KeptMsgID(noOrigin.DedupeKey, role)); err != nil {
			t.Fatalf("keep a copy with a header block and no origin: %v", err)
		}
		noHeader := listenerTestEnvelope(subject, "origin-drain-no-header")
		if _, err := rig.harness.client.JS().Publish(lane, marshalListenerEnvelope(t, noHeader)); err != nil {
			t.Fatalf("keep a copy with no header block: %v", err)
		}
		rig.gone(holder)
		rig.claim(rig.away, holder, role)
		agent := contracts.LegacyAgentSubject(holder)
		t.Run("of a copy the listener kept, with the header", func(t *testing.T) {
			requireOrigin(t, "the drain's forward", originsOf(t, rig.harness.client, agent, kept.EventID), subject)
		})
		t.Run("of a copy with a header block but no origin, as Dispatch keeps one", func(t *testing.T) {
			requireOrigin(t, "the drain's forward", originsOf(t, rig.harness.client, agent, noOrigin.EventID), lane)
		})
		t.Run("of a copy with no header block", func(t *testing.T) {
			requireOrigin(t, "the drain's forward", originsOf(t, rig.harness.client, agent, noHeader.EventID), lane)
		})
	})

	t.Run("the relay's takeover copy", func(t *testing.T) {
		t.Parallel()
		rig := newCrashRig(t)
		role, previous := originProject+".relay-copy", "ses_origin_relay_previous"
		const process = "process-of-the-origin-previous"
		subject := contracts.RoleTopicPrefix + role
		rig.gone(previous)
		if recorder := rig.claimThrough(rig.away, previous, role, process); recorder.Code != http.StatusOK {
			t.Fatalf("%s claims %s: status %d %s; want 200", previous, role, recorder.Code, recorder.Body.String())
		}
		item := publishOnLane(t, rig.lane, subject, subject, originForged, "a role message its holder had not read when it let the role go")
		requireOrigin(t, "the role lane's forward to "+previous, originsOf(t, rig.harness.client, contracts.LegacyAgentSubject(previous), item.EventID), subject)
		// A release writes no takeover record, so the relay, not a takeover pass, copies the frame
		// once the previous holder is back.
		releaseRoleThrough(t, rig.away, rig.harness.registry, previous, role, process)
		startSessionStandIn(t, rig.url, previous, answerDone)
		rig.register(rig.mux, previous, "epoch-2")
		requireOrigin(t, "the relay's copy on the kept lane", originsOf(t, rig.harness.client, bus.KeptRoleSubject(role), item.EventID), subject)
	})

	t.Run("the takeover pass's copy", func(t *testing.T) {
		t.Parallel()
		rig := newCrashRig(t)
		role, previous, holder := originProject+".pass-copy", "ses_origin_pass_previous", "ses_origin_pass_holder"
		subject := contracts.RoleTopicPrefix + role
		rig.gone(previous)
		rig.claim(rig.away, previous, role)
		item := publishOnLane(t, rig.lane, subject, subject, originForged, "a role message its holder had not read when the role was taken")
		requireOrigin(t, "the role lane's forward to "+previous, originsOf(t, rig.harness.client, contracts.LegacyAgentSubject(previous), item.EventID), subject)
		rig.gone(holder)
		rig.claim(rig.away, holder, role)
		requireOrigin(t, "the pass's copy on the kept lane", originsOf(t, rig.harness.client, bus.KeptRoleSubject(role), item.EventID), subject)
		requireOrigin(t, "the drain's forward of it to "+holder, originsOf(t, rig.harness.client, contracts.LegacyAgentSubject(holder), item.EventID), subject)
	})

	t.Run("the successor hand-over of a send route's copy", func(t *testing.T) {
		t.Parallel()
		rig := newCopiesRig(t)
		const role, replaced, successor = "origin-handover", "ses_origin_replaced", "ses_origin_successor"
		old := rig.startHolder(t, replaced)
		rig.claim(t, replaced, role, false)
		sent := postWithCallersOrigin(t, rig.mux, postJSON("/v1/messages/send", messageJSON(t, map[string]any{
			"target_session": replaced, "source": "agent", "source_session": "ses_origin_sender", "message": "a message its session never read",
		}, nil)), http.StatusOK)
		receiveFrames(t, old, 1)
		stored := contracts.LegacyAgentSubject(replaced)
		if got := originsOf(t, rig.harness.client, stored, sent.EventID); slices.Contains(got, originCaller) {
			t.Errorf("the send route's copy on %s carries Envoy-Origin-Subject %q, its caller's own value among them", stored, got)
		}
		rig.crash(t, replaced, old)
		rig.sessionClock.advance(session.LiveWindow + 30*time.Second)
		taker := rig.startTaker(t, successor)
		rig.claimReplacing(t, successor, role, replaced, "")
		rig.watch(t, taker, successor, role, sent.EventID)
		requireOrigin(t, "the copy handed over to "+successor, originsOf(t, rig.harness.client, contracts.LegacyAgentSubject(successor), sent.EventID), stored)
	})

	t.Run("a session's core publish on a role subject, on its own grant", func(t *testing.T) {
		t.Parallel()
		const machine, publisher = "test-machine", "ses_origin_granted_publisher"
		listenerSeed, listenerPublic := testnats.User(t)
		sessionSeed, sessionPublic := testnats.User(t)
		grantOf := func(p natsgrant.Permissions) testnats.Grant {
			return testnats.Grant{
				Publish:   testnats.GrantRules{Allow: p.Publish, Deny: p.PublishDeny},
				Subscribe: testnats.GrantRules{Allow: p.Subscribe, Deny: p.SubscribeDeny},
			}
		}
		sessionGrant, err := natsgrant.Session(publisher)
		if err != nil {
			t.Fatal(err)
		}
		// The sends a session's grant is to gain: its project's role and agent subjects.
		sessionGrant.Publish = append(sessionGrant.Publish, contracts.RoleTopicPrefix+originProject+".*", contracts.AgentTopicPrefix+originProject+".*")
		server := testnats.StartGranted(t,
			testnats.GrantedUser{Public: listenerPublic, Grant: grantOf(natsgrant.Listener(machine))},
			testnats.GrantedUser{Public: sessionPublic, Grant: grantOf(sessionGrant)},
		)
		bustest.ProvisionURL(t, server.AdminURL, 1)
		asListener := bus.WithEnvironment(testnats.SeedOnly(listenerSeed))
		client, err := bus.ConnectOwningStream([]string{server.URL()}, heldClient(t, bus.WithReplicas(1), asListener)...)
		if err != nil {
			t.Fatalf("connect as the listener: %v", err)
		}
		t.Cleanup(client.Close)
		harness := newListenerDeliveryHarnessOn(t, client)
		roleLane, _, err := bus.ConnectRoleLane([]string{server.URL()}, machine, harness.coreHandler, heldClient(t, asListener)...)
		if err != nil {
			t.Fatalf("open the role lane as the listener: %v", err)
		}
		t.Cleanup(roleLane.Close)
		conn, err := testnats.ConnectSeed(t, server.URL(), sessionSeed)
		if err != nil {
			t.Fatalf("connect as %s: %v", publisher, err)
		}
		t.Cleanup(conn.Close)

		held, holder := originProject+".granted-held", "ses_origin_granted_holder"
		claimRoleWith(t, harness, holder, held, session.SessionEntry{MachineID: machine, SelfSubscribed: true})
		toHeld := publishOnLane(t, conn, contracts.RoleTopicPrefix+held, contracts.RoleTopicPrefix+held, originCaller, "a session's role message to a held role")
		requireOrigin(t, "the role lane's forward to "+holder, originsOf(t, client, contracts.LegacyAgentSubject(holder), toHeld.EventID), contracts.RoleTopicPrefix+held)

		unheld, claimant := originProject+".granted-unheld", "ses_origin_granted_claimant"
		toUnheld := publishOnLane(t, conn, contracts.RoleTopicPrefix+unheld, contracts.RoleTopicPrefix+unheld, originCaller, "a session's role message to a role nobody holds")
		requireOrigin(t, "the role lane's kept copy", originsOf(t, client, bus.KeptRoleSubject(unheld), toUnheld.EventID), contracts.RoleTopicPrefix+unheld)
		if err := harness.sessions.Put(claimant, session.SessionEntry{MachineID: machine, SelfSubscribed: true}); err != nil {
			t.Fatalf("register %s: %v", claimant, err)
		}
		cfg := harness.config
		deps := holdRouteBounds(&listenerDeps{client: client, registry: harness.registry, sessions: harness.sessions, delivery: &cfg, confirmed: newConfirmedRecord(t)})
		claimed := httptest.NewRecorder()
		roleSetHandler(deps, machine, logging.New("test")).ServeHTTP(claimed, postJSON("/v1/roles/set", `{"session_id":"`+claimant+`","role":"`+unheld+`"}`))
		if claimed.Code != http.StatusOK {
			t.Fatalf("%s claims %s: status %d %s; want 200", claimant, unheld, claimed.Code, claimed.Body.String())
		}
		requireOrigin(t, "the drain's forward of the kept copy to "+claimant,
			originsOf(t, client, contracts.LegacyAgentSubject(claimant), toUnheld.EventID), contracts.RoleTopicPrefix+unheld)
	})
}
