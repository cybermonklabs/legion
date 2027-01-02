//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/roleholder"
)

const (
	StoppedAgent  = "stopped-1"
	StoppedNewest = "stopped-2"
	HandedOffRole = "legion-test-test-1-planner"
	UnstartedRole = "legion-test-test-1-reviewer"
)

// stoppedAgentListener is an Envoy on which StoppedAgent and StoppedNewest are stopped and their daemon takes
// what goes to them, unless NotAnswering. Everybody else is gone. A role's publish is kept for the role, but for
// HandedOffRole's, which goes to StoppedNewest.
type stoppedAgentListener struct {
	*envoytest.Envoy
	RefuseSends  atomic.Bool
	StoreSends   atomic.Bool
	NotAnswering atomic.Bool
	// WritesFalse has the answer for a role write its false field, and not leave it out.
	WritesFalse        atomic.Bool
	RolesDown          atomic.Bool
	HolderUnresponsive atomic.Bool
	PublishAnswer      atomic.Int32
	RoleHolder         atomic.Pointer[string]

	mu        sync.Mutex
	sends     []string
	publishes []map[string]any
	handoffs  []string
}

func NewStoppedAgentListener(t *testing.T) *stoppedAgentListener {
	t.Helper()
	listener := &stoppedAgentListener{Envoy: envoytest.New(t)}
	listener.Anyone(func(id string) envoytest.Session {
		return envoytest.Session{
			ID: id, Unrecorded: true, Probe: listenerwire.ResolvedGone,
			HandsOff: (id == StoppedAgent || id == StoppedNewest) && !listener.NotAnswering.Load(),
		}
	})
	listener.Before(func(_ context.Context, call envoytest.Call) error {
		switch {
		case call.Ask == envoytest.AskRole && listener.RolesDown.Load():
			return envoytest.Unavailable("service starting")
		case !call.Sends():
			return nil
		}
		listener.mu.Lock()
		defer listener.mu.Unlock()
		listener.sends = append(listener.sends, call.Send.Session)
		switch {
		case listener.RefuseSends.Load():
			return envoytest.NoSession(call.Send.Session)
		case listener.StoreSends.Load():
			return envoytest.Outcome(listenerwire.DispatchOutcomeStopped, "")
		}
		listener.handoffs = append(listener.handoffs, listenerwire.LegionHandoffSubject("test", call.Send.Session))
		return nil
	})
	listener.AnswerEachRole(func(w http.ResponseWriter, r *http.Request) {
		role := strings.TrimPrefix(r.URL.Path, "/v1/roles/")
		holder := listener.RoleHolder.Load()
		if holder == nil {
			refusal := map[string]any{"error": "no holder for role " + role, "reason": roleholder.Unclaimed}
			if answering := !listener.NotAnswering.Load(); answering || listener.WritesFalse.Load() {
				refusal["answering"] = answering
			}
			envoytest.WriteJSON(w, http.StatusNotFound, refusal)
			return
		}
		state := listenerwire.ResolvedLive
		if listener.HolderUnresponsive.Load() {
			state = listenerwire.ResolvedUnresponsive
		}
		envoytest.WriteJSON(w, http.StatusOK, listenerwire.RoleHolder{
			Role: role, Holder: *holder, HolderState: listenerwire.SessionState(state), Title: "planner " + *holder,
			Capabilities: []string{"aside", "btw", "steer"},
		})
	})
	listener.AnswerPublish(func(w http.ResponseWriter, r *http.Request) { listener.publish(t, w, r) })
	return listener
}

func (l *stoppedAgentListener) publish(t *testing.T, w http.ResponseWriter, r *http.Request) {
	var input map[string]any
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		t.Errorf("decode a publish for a role: %v", err)
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.publishes = append(l.publishes, input)
	count := len(l.publishes)
	topic, _ := input["topic"].(string)
	name, isRole := strings.CutPrefix(topic, contracts.RoleTopicPrefix)
	claim, err := contracts.RoleClaimOf(name)
	if !isRole || err != nil {
		t.Errorf("read the role of the publish on %q: %v", topic, err)
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	switch {
	case l.PublishAnswer.Load() == http.StatusOK:
		envoytest.WriteJSON(w, http.StatusOK, map[string]any{
			"event_id": "delivered-" + strconv.Itoa(count), "topic": topic, "holder": "woken", "holder_state": "live",
		})
	case l.PublishAnswer.Load() == http.StatusNotFound:
		envoytest.WriteJSON(w, http.StatusNotFound, map[string]any{
			"error": "no holder for role " + claim.Key, "reason": "unclaimed", "claim_revision": 0,
		})
	case claim.Key == HandedOffRole && !l.NotAnswering.Load():
		l.handoffs = append(l.handoffs, listenerwire.LegionHandoffSubject("test", StoppedNewest))
		envoytest.WriteJSON(w, http.StatusOK, map[string]any{
			"event_id": "handed-off-" + strconv.Itoa(count), "topic": topic, "recipient": StoppedNewest,
		})
	default:
		envoytest.WriteJSON(w, http.StatusAccepted, map[string]any{
			"event_id": "kept-" + strconv.Itoa(count), "topic": topic, "kept": true,
			"kept_reason": "unclaimed", "kept_until": 1793003600000,
		})
	}
}

func (l *stoppedAgentListener) Sent() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string{}, l.sends...)
}

func (l *stoppedAgentListener) Published() []map[string]any {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]map[string]any{}, l.publishes...)
}

func (l *stoppedAgentListener) HandedOff() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string{}, l.handoffs...)
}

func RequireHandedOffTo(t *testing.T, listener *stoppedAgentListener, sessionID string, count int) {
	t.Helper()
	subject := listenerwire.LegionHandoffSubject("test", sessionID)
	if got := listener.HandedOff(); len(got) != count || slices.ContainsFunc(got, func(handed string) bool { return handed != subject }) {
		t.Fatalf("the listener handed off %v, want %d hand-offs on %s", got, count, subject)
	}
}

func AssertHandedOff(t *testing.T, name string, message model.Message, sessionID string) {
	t.Helper()
	if got := message.Deliveries; len(got) != 1 || got[0].Attempt != 1 || got[0].State != "sent" ||
		got[0].SessionID != sessionID || got[0].Error != nil {
		t.Fatalf("%s: deliveries = %#v, want attempt 1 sent to %s", name, got, sessionID)
	}
}

func ReplyAs(t *testing.T, handler http.Handler, messageID, sessionID, body string) *httptest.ResponseRecorder {
	t.Helper()
	return BearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+messageID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": sessionID}, "attempt": 1, "body": body,
	})
}

func AssertAnswered(t *testing.T, name string, response *httptest.ResponseRecorder, messageID string) {
	t.Helper()
	if response.Code != http.StatusCreated {
		t.Fatalf("%s: reply status=%d body=%s, want 201", name, response.Code, response.Body.String())
	}
	if reply := DecodeBody[model.Message](t, response); reply.InReplyTo == nil || *reply.InReplyTo != messageID {
		t.Fatalf("%s: reply = %#v, want it in %s's thread", name, reply, messageID)
	}
}

func AnswerWhileClockHeld(t *testing.T, what string, request func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	var response *httptest.ResponseRecorder
	testwait.Returns(t, what, func() { response = request() })
	return response
}

func CreateIssueMessageWhileClockHeld(
	t *testing.T, handler http.Handler, issueKey string, input map[string]any, login string,
) model.Message {
	t.Helper()
	response := AnswerWhileClockHeld(t, "the message's create on "+issueKey+" to answer", func() *httptest.ResponseRecorder {
		return DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/messages", input, login)
	})
	if response.Code != http.StatusCreated {
		t.Fatalf("create message: status=%d body=%s", response.Code, response.Body.String())
	}
	return DecodeBody[model.Message](t, response)
}
