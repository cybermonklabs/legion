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

type stoppedAgentListener struct {
	*envoytest.Envoy
	RefuseSends  atomic.Bool
	StoreSends   atomic.Bool
	NotAnswering atomic.Bool
	RolesDown    atomic.Bool

	mu       sync.Mutex
	handoffs []string
}

// NewStoppedAgentListener is an Envoy of stopped sessions. A Legion daemon takes what goes to StoppedAgent, to
// StoppedNewest and to HandedOffRole, whose last holder was StoppedNewest, unless NotAnswering says that none does.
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
		case call.Ask == envoytest.AskRoleSend && call.Role == HandedOffRole && call.Send.Session == "" && !listener.NotAnswering.Load():
			listener.handOff(StoppedNewest)
			return envoytest.RoleAnswer(rolesend.Answer{Outcome: rolesend.Delivered, EventID: call.Send.EventID, Holder: StoppedNewest})
		case call.Ask != envoytest.AskResolve:
			return nil
		case listener.RefuseSends.Load():
			return envoytest.NoSession(call.Send.Session)
		case listener.StoreSends.Load():
			return envoytest.Outcome(listenerwire.DispatchOutcomeStopped, "")
		}
		listener.handOff(call.Send.Session)
		return nil
	})
	return listener
}

// Claim makes session, which is at work, the holder of role.
func (l *stoppedAgentListener) Claim(role, session string) {
	l.Set(envoytest.Live(session, "planner "+session, "aside", "btw", "steer"))
	l.Hold(role, session)
}

func (l *stoppedAgentListener) handOff(session string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.handoffs = append(l.handoffs, listenerwire.LegionHandoffSubject("test", session))
}

// Sent is the session of each send to a session, in order.
func (l *stoppedAgentListener) Sent() []string {
	sent := []string{}
	for _, call := range l.Each(envoytest.AskResolve) {
		sent = append(sent, call.Send.Session)
	}
	return sent
}

// Published is each send to a role, in order.
func (l *stoppedAgentListener) Published() []envoytest.Send {
	published := []envoytest.Send{}
	for _, call := range l.Each(envoytest.AskRoleSend) {
		published = append(published, *call.Send)
	}
	return published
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
