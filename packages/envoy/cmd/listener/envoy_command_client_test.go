package main

import (
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/listenerclient"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestEnvoyCommandClientTaskAliasRoundTrip(t *testing.T) {
	t.Parallel()
	const parent, peer = "parent", "peer"
	const child, unknown = "subagent~cGFyZW50~task", "subagent~cGFyZW50~unknown"
	const peerTopic, childTopic = "notifications.agent.peer", "notifications.agent." + child
	rig := newEdgeRigServing(t, []string{"PRIV"})
	parentRelay := startSessionStandIn(t, rig.url, parent, answerDone)
	peerRelay := startSessionStandIn(t, rig.url, peer, answerDone)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		signed := rig.caller.Signed(t, r.Method, listenerBrokerOrigin+r.URL.EscapedPath(), token)
		r.Host = strings.TrimPrefix(listenerBrokerOrigin, "http://")
		for _, key := range []string{"Authorization", "DPoP"} {
			r.Header.Set(key, signed.Header.Get(key))
		}
		rig.handler.ServeHTTP(w, r)
	}))
	t.Cleanup(listener.Close)
	newClient := func(id string) *listenerclient.Caller {
		t.Helper()
		c, err := listenerclient.NewCaller(t.Context(), listenerclient.Options{BaseURL: listener.URL, Bearer: rig.namedToken(id, "PRIV"), UserAgent: "envoy/test session send"})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	sender, recipient := newClient(parent), newClient(peer)
	for _, entry := range []struct {
		client  *listenerclient.Caller
		session string
		topics  []string
	}{{sender, parent, []string{childTopic}}, {recipient, peer, nil}} {
		answer, err := entry.client.Subscribe(t.Context(), listenerwire.SubscribeRequest{SessionID: entry.session, Topics: entry.topics, Capabilities: []string{"aside"}, SelfSubscribed: true, Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: "client-round-trip"}})
		if err != nil || (entry.session == parent && !answer.Value.SubagentDirect) {
			t.Fatalf("registration = %s, %v", answer.Raw, err)
		}
	}
	send := func(c *listenerclient.Caller, from, to, key string) (listenerclient.Result[listenerwire.SendResponse], error) {
		return c.Send(t.Context(), listenerwire.SendRequest{TargetSession: to, MessageBody: listenerwire.MessageBody{SourceSession: from, Message: key, IdempotencyKey: key}})
	}
	for _, entry := range []struct {
		client               *listenerclient.Caller
		relay                *sessionStandIn
		from, to, key, topic string
	}{{sender, peerRelay, child, peer, "question", peerTopic}, {recipient, parentRelay, peer, child, "reply", childTopic}} {
		answer, err := send(entry.client, entry.from, entry.to, entry.key)
		if err != nil || answer.Value.Recipient != entry.to || answer.Value.EventID == "" {
			t.Fatalf("send %s = %s, %v", entry.key, answer.Raw, err)
		}
		frame := receiveFrames(t, entry.relay, 1)[0].item
		if frame.EventID != answer.Value.EventID || frame.SourceSession != entry.from || frame.Topic != entry.topic {
			t.Fatalf("frame = %+v; want %s from %s on %s", frame, answer.Value.EventID, entry.from, entry.topic)
		}
		repeated, err := send(entry.client, entry.from, entry.to, entry.key)
		if err != nil || !repeated.Value.Duplicate || repeated.Value.EventID != answer.Value.EventID {
			t.Fatalf("replay = %s, %v; want duplicate of %s", repeated.Raw, err, answer.Value.EventID)
		}
	}
	forbid := func(err error) {
		t.Helper()
		var refusal *listenerclient.Error
		if !errors.As(err, &refusal) || refusal.Status != http.StatusForbidden {
			t.Fatalf("error = %v; want listener's 403", err)
		}
	}
	_, err := send(sender, unknown, peer, "unregistered")
	forbid(err)
	_, err = send(recipient, child, peer, "different-owner")
	forbid(err)
	_, err = sender.Publish(t.Context(), listenerwire.PublishRequest{Topic: "notifications.team.test", MessageBody: listenerwire.MessageBody{SourceSession: child, Message: "invalid alias", IdempotencyKey: "publish-alias"}})
	forbid(err)
}

func TestEnvoyCommandRoleSetWireMembers(t *testing.T) {
	t.Parallel()
	base := []string{"session_id", "machine_id", "dir", "topics", "updated_at", "holder_epoch"}
	for _, tc := range []struct {
		role    string
		members []string
	}{
		{role: "_.wire-test", members: base},
		{role: "wire-test", members: append(slices.Clone(base), "warnings")},
	} {
		t.Run(tc.role, func(t *testing.T) {
			t.Parallel()
			rig := newBrokerRig(t)
			const id = "ses_role_wire"
			rig.register(t, id)
			const token = "role-wire-token"
			rig.broker.Says(token, sessionAnswer(id, "ada@example.com", rig.caller.JKT()))
			resp := rig.send(t, token, "/v1/roles/set", `{"session_id":"ses_role_wire","role":"`+tc.role+`"}`)
			requireStatus(t, resp, http.StatusOK, "role claim")
			var members map[string]json.RawMessage
			if err := json.Unmarshal(resp.Body.Bytes(), &members); err != nil {
				t.Fatal(err)
			}
			got := slices.Sorted(maps.Keys(members))
			if want := slices.Sorted(slices.Values(tc.members)); !slices.Equal(got, want) {
				t.Fatalf("role answer members = %q, want %q: %s", got, want, resp.Body.String())
			}
			var answer listenerwire.RoleSetResponse
			if err := json.Unmarshal(resp.Body.Bytes(), &answer); err != nil {
				t.Fatal(err)
			}
			if answer.SessionID != id || answer.HolderEpoch == 0 {
				t.Fatalf("role answer = %+v, want session %s with a holder epoch", answer, id)
			}
		})
	}
}
