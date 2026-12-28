package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/nats-io/nats.go"
)

func TestTaskSubagentDirectSend(t *testing.T) {
	t.Parallel()
	const (
		parent       = "parent"
		peer         = "peer"
		child        = "subagent~cGFyZW50~task"
		unknown      = "subagent~cGFyZW50~task2"
		childSubject = "notifications.agent." + child
		peerSubject  = "notifications.agent.peer"
	)
	rig := newEdgeRigServing(t, []string{"PRIV"})
	parentToken := rig.namedToken(parent, "PRIV")
	peerToken := rig.namedToken(peer, "PRIV")
	parentRelay := startSessionStandIn(t, rig.url, parent, answerDone)
	peerRelay := startSessionStandIn(t, rig.url, peer, answerDone)
	subscribe := func(t *testing.T, token, id string, topics ...string) *httptest.ResponseRecorder {
		t.Helper()
		response := rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", marshalled(t, listenerwire.SubscribeRequest{
			SessionID: id, Topics: topics, SelfSubscribed: true, Capabilities: []string{"aside"},
			Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: "epoch-1"},
		}))
		requireStatus(t, response, http.StatusOK, "registration of "+id)
		return response
	}
	registration := subscribe(t, parentToken, parent, childSubject)
	var capabilities struct {
		SubagentDirect bool `json:"subagent_direct"`
	}
	if err := json.Unmarshal(registration.Body.Bytes(), &capabilities); err != nil || !capabilities.SubagentDirect {
		t.Errorf("registration = %s (%v), want subagent_direct: true", registration.Body.String(), err)
	}
	subscribe(t, peerToken, peer)
	send := func(t *testing.T, token, source, target, key string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.call(t, http.MethodPost, token, "/v1/messages/send", marshalled(t, map[string]any{
			"source_session": source, "target_session": target, "message": "direct message", "idempotency_key": key,
		}))
	}
	delivered := func(t *testing.T, res *httptest.ResponseRecorder, relay *sessionStandIn, recipient, topic, source, stamp string) listenerwire.SendResponse {
		t.Helper()
		requireStatus(t, res, http.StatusOK, "direct send to "+recipient)
		var answer listenerwire.SendResponse
		if err := json.Unmarshal(res.Body.Bytes(), &answer); err != nil {
			t.Fatalf("decode send response: %v", err)
		}
		frame := receiveFrames(t, relay, 1)[0].item
		if answer.Recipient != recipient || answer.State != sessionStateConnected || frame.EventID != answer.EventID ||
			frame.Topic != topic || frame.SourceSession != source || frame.Sender == nil || frame.Sender.SessionID != stamp {
			t.Fatalf("send response %+v, frame %+v; want connected recipient %s on %s from %s stamped as %s", answer, frame, recipient, topic, source, stamp)
		}
		return answer
	}
	t.Run("child sends as child and repeats its own receipt", func(t *testing.T) {
		first := delivered(t, send(t, parentToken, child, peer, "question"), peerRelay, peer, peerSubject, child, parent)
		repeat := send(t, parentToken, child, peer, "question")
		requireStatus(t, repeat, http.StatusOK, "repeated child send")
		var answer listenerwire.SendResponse
		if err := json.Unmarshal(repeat.Body.Bytes(), &answer); err != nil || !answer.Duplicate || answer.EventID != first.EventID || answer.SourceSession != child {
			t.Fatalf("repeat = %s (%v), want the child's stored event %s", repeat.Body.String(), err, first.EventID)
		}
	})
	t.Run("peer reply goes to the alias through its parent relay", func(t *testing.T) {
		delivered(t, send(t, peerToken, peer, child, "reply"), parentRelay, child, childSubject, peer, peer)
	})
	t.Run("peer cannot send as another parent's child", func(t *testing.T) {
		requireStatus(t, send(t, peerToken, child, parent, "cross-parent"), http.StatusForbidden, "cross-parent source alias")
	})
	t.Run("parent cannot send as an unregistered child", func(t *testing.T) {
		requireStatus(t, send(t, parentToken, unknown, parent, "unknown-source"), http.StatusForbidden, "unknown source alias")
	})
	t.Run("unknown target does not publish or wake", func(t *testing.T) {
		requireStatus(t, send(t, peerToken, peer, unknown, "unknown-target"), http.StatusNotFound, "unknown target alias")
		for _, subject := range []string{"notifications.agent." + unknown, "notifications.agent.parent", bus.LegionWakeTopic} {
			if _, err := rig.deps.client.LastStoredMessage(t.Context(), subject); !errors.Is(err, nats.ErrMsgNotFound) {
				t.Fatalf("read %s after refusing unknown alias: %v, want no stored message", subject, err)
			}
		}
	})
	t.Run("ordinary send still reaches the parent", func(t *testing.T) {
		delivered(t, send(t, peerToken, peer, parent, "parent-send"), parentRelay, parent, "notifications.agent.parent", peer, peer)
	})
	t.Run("alias lookup is not a queueable missing session", func(t *testing.T) {
		for _, query := range []string{"?include=unresponsive,stopped", "?view=registration"} {
			reply := rig.call(t, http.MethodGet, peerToken, "/v1/registry/"+child+query, "")
			requireStatus(t, reply, http.StatusForbidden, "lookup of "+child+query)
		}
	})
	t.Run("disconnected parent cannot receive an alias reply", func(t *testing.T) {
		const offline = "offline"
		const offlineAlias = "subagent~b2ZmbGluZQ~task"
		const offlineSubject = "notifications.agent." + offlineAlias
		subscribe(t, rig.namedToken(offline, "PRIV"), offline, offlineSubject)
		requireStatus(t, send(t, peerToken, peer, offlineAlias, "parent-disconnected"), http.StatusConflict, "send to a disconnected alias")
		if _, err := rig.deps.client.LastStoredMessage(t.Context(), offlineSubject); !errors.Is(err, nats.ErrMsgNotFound) {
			t.Fatalf("read %s after refusing the disconnected alias: %v, want no stored message", offlineSubject, err)
		}
	})
	t.Run("reserved prefix cannot register a real session", func(t *testing.T) {
		for _, id := range []string{child, "subagent~invalid"} {
			token := rig.namedToken(id, "PRIV")
			requireStatus(t, rig.subscribe(t, token, id), http.StatusBadRequest, "registration of "+id)
		}
	})
}

func TestTaskSubagentDirectSendRejectsSpecialRoutes(t *testing.T) {
	t.Parallel()
	const alias = "subagent~cGFyZW50~task"
	d := newEdgeRigServing(t, nil).deps
	useDispatchPrincipal(d, rigDispatchPrincipal)
	for _, tc := range []struct {
		name, body string
	}{
		{"Dispatch source", `{"source":"dispatch","target_session":"` + alias + `","message":"x"}`},
		{"role mark", `{"role":"reviewer","target_session":"` + alias + `","message":"x"}`},
		{"explicit hand-off", `{"handoff":true,"source_session":"` + alias + `","target_session":"peer","message":"x"}`},
		{"targeted Dispatch payload", `{"target_session":"` + alias + `","message":"x","payload":"{\"delivery\":{\"mode\":\"steer\"}}"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/v1/messages/send", strings.NewReader(tc.body))
			r = r.WithContext(withVerifiedPrincipal(r.Context(), rigDispatchPrincipal))
			w := httptest.NewRecorder()
			sendHandler(d, logging.New("test")).ServeHTTP(w, r)
			requireStatus(t, w, http.StatusForbidden, tc.name)
		})
	}
	for _, tc := range []struct {
		name, body string
		status     int
	}{
		{"alias source", `{"source_session":"` + alias + `","topic":"notifications.team.test","message":"x"}`, http.StatusForbidden},
		{"alias target", `{"topic":"notifications.agent.` + alias + `","message":"x"}`, http.StatusBadRequest},
	} {
		t.Run("publish refuses "+tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/v1/messages/publish", strings.NewReader(tc.body))
			w := httptest.NewRecorder()
			publishHandler(d, logging.New("test")).ServeHTTP(w, r)
			requireStatus(t, w, tc.status, tc.name)
		})
	}
}
