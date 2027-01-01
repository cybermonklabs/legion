//go:build testhooks

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
)

func TestPublishHandler_RoleMessageReachesTheCurrentHolderWithoutTheRoleLane(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const role = "legion-delivery"
	roleTopic := contracts.RoleTopicPrefix + role
	if _, _, err := harness.registry.SetRole("ses_role_a", "test-machine", role, false); err != nil {
		t.Fatalf("claim role for A: %v", err)
	}
	claimDeps := &listenerDeps{registry: harness.registry, sessions: harness.sessions, delivery: &harness.config}
	if err := harness.sessions.Put("ses_role_b", session.SessionEntry{
		MachineID:      "test-machine",
		SelfSubscribed: true,
	}); err != nil {
		t.Fatalf("register role B: %v", err)
	}

	claimRecorder := httptest.NewRecorder()
	claimRequest := httptest.NewRequest(http.MethodPost, "/v1/roles/set", strings.NewReader(`{"session_id":"ses_role_b","role":"legion-delivery"}`))
	roleSetHandler(claimDeps, "test-machine", logging.New("test")).ServeHTTP(claimRecorder, claimRequest)
	if claimRecorder.Code != http.StatusOK {
		t.Fatalf("claim registered role B: status = %d, body = %s", claimRecorder.Code, claimRecorder.Body.String())
	}

	probeA, err := harness.client.Conn.SubscribeSync(contracts.LegacyAgentSubject("ses_role_a"))
	if err != nil {
		t.Fatalf("subscribe A agent subject: %v", err)
	}
	t.Cleanup(func() { _ = probeA.Unsubscribe() })
	probeB, err := harness.client.Conn.SubscribeSync(contracts.LegacyAgentSubject("ses_role_b"))
	if err != nil {
		t.Fatalf("subscribe B agent subject: %v", err)
	}
	t.Cleanup(func() { _ = probeB.Unsubscribe() })
	laneProbe, err := harness.client.Conn.SubscribeSync(contracts.RoleTopicPrefix + ">")
	if err != nil {
		t.Fatalf("subscribe to the role lane: %v", err)
	}
	t.Cleanup(func() { _ = laneProbe.Unsubscribe() })
	if err := harness.client.Conn.Flush(); err != nil {
		t.Fatalf("flush role subscriptions: %v", err)
	}
	if harness.client.SubOKForTest() {
		t.Fatal("role lane should not create a JetStream consumer")
	}

	state := harness.publishDeps(t)
	handler := publishHandler(state, logging.New("test"))
	publishRole := func(topic, source string) contracts.Envelope {
		t.Helper()
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/v1/messages/publish", strings.NewReader(`{"topic":"`+topic+`","message":"role event","source":"`+source+`"}`))
		handler.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusOK {
			t.Fatalf("publish role topic %q: status = %d, body = %s", topic, recorder.Code, recorder.Body.String())
		}
		var item contracts.Envelope
		if err := json.NewDecoder(recorder.Body).Decode(&item); err != nil {
			t.Fatalf("decode published role envelope: %v", err)
		}
		return item
	}

	item := publishRole(roleTopic, "agent")
	forwardedMessage, err := probeB.NextMsgWithContext(testwait.Context(t))
	if err != nil {
		t.Fatalf("read forwarded role event for B: %v", err)
	}
	if forwardedMessage.Subject != contracts.LegacyAgentSubject("ses_role_b") {
		t.Fatalf("forwarded subject = %q, want B agent subject", forwardedMessage.Subject)
	}
	var forwarded contracts.Envelope
	if err := json.Unmarshal(forwardedMessage.Data, &forwarded); err != nil {
		t.Fatalf("decode forwarded role envelope: %v", err)
	}
	if forwarded.Topic != roleTopic {
		t.Fatalf("forwarded envelope topic = %q, want original role topic %q", forwarded.Topic, roleTopic)
	}
	if forwarded.EventID != item.EventID {
		t.Fatalf("forwarded event id = %q, want %q", forwarded.EventID, item.EventID)
	}
	if forwarded.Source != item.Source {
		t.Fatalf("forwarded source = %q, want original source %q", forwarded.Source, item.Source)
	}
	if !strings.HasPrefix(forwarded.DedupeKey, "envoy.role.forward.") {
		t.Fatalf("forwarded dedupe key = %q, want arbiter prefix", forwarded.DedupeKey)
	}
	externalHuman := publishRole(roleTopic, "human")
	externalMessage, err := probeB.NextMsgWithContext(testwait.Context(t))
	if err != nil {
		t.Fatalf("read human-sourced role event for B: %v", err)
	}
	var externalForwarded contracts.Envelope
	if err := json.Unmarshal(externalMessage.Data, &externalForwarded); err != nil {
		t.Fatalf("decode human-sourced forwarded envelope: %v", err)
	}
	if externalForwarded.EventID == item.EventID {
		t.Fatalf("B received duplicate forwarded role event %s before the forward of the send after it", item.EventID)
	}
	if externalForwarded.Source != "human" {
		t.Fatalf("human-sourced forwarded source = %q, want human", externalForwarded.Source)
	}
	if externalForwarded.EventID != externalHuman.EventID {
		t.Fatalf("human-sourced forwarded event id = %q, want %q", externalForwarded.EventID, externalHuman.EventID)
	}

	agentForwards := func() uint64 {
		info, err := harness.client.JS().StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: contracts.AgentTopicPrefix + ">"})
		if err != nil {
			t.Fatalf("read notification stream: %v", err)
		}
		var held uint64
		for _, count := range info.State.Subjects {
			held += count
		}
		return held
	}
	testwait.Until(t, "the stream to hold the two agent-subject role forwards", func() (string, bool) {
		forwards := agentForwards()
		if forwards > 2 {
			t.Fatalf("agent-subject role forwards were captured %d times, want at most two", forwards)
		}
		return fmt.Sprintf("%d forwards", forwards), forwards == 2
	})
	nothingHeardBefore(t, probeA, "a post-takeover role event for A")
	nothingHeardBefore(t, probeB, "a second copy of a role forward for B")
	nothingHeardBefore(t, laneProbe, "a role event the route published on the role lane")
}
