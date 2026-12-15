//go:build twobuild

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// ───── a stopped Legion agent whose daemon answers ──────────────────────────

// handoffListener stands in for the Envoy listener both builds deliver through (ENVOY_URL), as a
// listener of this tree answers for a stopped Legion agent whose project's daemon answers: its
// read of that session (GET /v1/registry/<id>) is the no-live-session 404 carrying handoff true
// (listenerwire.NoLiveSessionRefusal.Handoff), and it hands a send to that session to the agent's
// daemon, answering it 200 with the session as recipient and no state. A build that reads no
// handoff, as the release before this one, takes the 404 as no live session. It records the
// session of every send it takes. Every other route is a 404.
type handoffListener struct {
	*httptest.Server

	mu    sync.Mutex
	sends []string
}

func startHandoffListener(t *testing.T) *handoffListener {
	t.Helper()
	listener := &handoffListener{}
	listener.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
			id := strings.TrimPrefix(r.URL.Path, "/v1/registry/")
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "no live session " + id, "state": "gone", "handoff": true})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var input struct {
				TargetSession string `json:"target_session"`
			}
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				t.Errorf("decode a send to the listener: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			listener.mu.Lock()
			listener.sends = append(listener.sends, input.TargetSession)
			count := len(listener.sends)
			listener.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"event_id": "handed-off-" + strconv.Itoa(count), "recipient": input.TargetSession})
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		}
	}))
	t.Cleanup(listener.Close)
	return listener
}

func (l *handoffListener) sent() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string{}, l.sends...)
}

// servedDelivery is one attempt of a message as GET /api/v1/issues/<key>/messages answers it.
type servedDelivery struct {
	Attempt   int     `json:"attempt"`
	SessionID string  `json:"session_id"`
	State     string  `json:"state"`
	ReplyID   *string `json:"reply_id"`
}

// messageDeliveriesOn is the attempts of message id as process p serves its issue's messages.
func messageDeliveriesOn(t *testing.T, p *dispatchProcess, key, id string) []servedDelivery {
	t.Helper()
	var rows []struct {
		Message struct {
			ID         string           `json:"id"`
			Deliveries []servedDelivery `json:"deliveries"`
		} `json:"message"`
	}
	getJSON(t, p, "/api/v1/issues/"+key+"/messages", &rows)
	for _, row := range rows {
		if row.Message.ID == id {
			return row.Message.Deliveries
		}
	}
	t.Fatalf("GET /api/v1/issues/%s/messages holds no message %s", key, id)
	return nil
}

// A targeted message and a mention to a stopped Legion agent whose daemon answers (the listener's
// session read says handoff) are sent there by this tree and recorded sent to that session; the
// release before this one reads no handoff and records the message queued by Dispatch itself and
// the mention failed, "no live session". Neither build's row strands the other:
//
//   - the previous build serves this tree's rows as they are, sent to the agent's session, the state
//     a tab of either build shows as delivered, never one that waits;
//   - the previous build takes the reply the agent's daemon posts as that session on this tree's
//     attempt, and both builds then serve the attempt answered;
//   - this tree serves the previous build's rows as that build wrote them, the message queued for
//     the session and the mention failed with no live session, which a page of this tree shows as
//     it shows any such row.
//
// The handed-off send carries no keep and no expiry: the listener hands it to the daemon at once,
// so no expiry notice of it reaches either outbox.
func TestTwoBuildsReadEachOthersSendsToAStoppedLegionAgent(t *testing.T) {
	t.Parallel()
	listener := startHandoffListener(t)
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	env := map[string]string{"ENVOY_URL": listener.URL}
	previous := builds.startPrevious(t, env)
	current := builds.startCurrent(t, env)

	project := uniqueProjectKey(t, "HAND")
	previous.createProject(t, project, "A stopped Legion agent")
	const agent = "stopped-agent-1"
	target := "session:" + agent

	sendBoth := func(p *dispatchProcess) (key, message, comment string) {
		t.Helper()
		key, _ = p.createIssueIn(t, project, "Sent to a stopped agent on the "+builds.buildName(p), "before")
		created := p.call(t, http.MethodPost, "/api/v1/issues/"+key+"/messages",
			jsonBody(t, map[string]any{"body": "Who planned this?", "target": target, "delivery": "aside"}), http.StatusCreated)
		var posted struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(created, &posted); err != nil || posted.ID == "" {
			t.Fatalf("the %s's message to %s: %v: %s", builds.buildName(p), target, err, created)
		}
		comment = p.mention(t, key, "Can the planner explain this?", target)
		return key, posted.ID, comment
	}
	mentionRow := func(comment string) unheldRoleAttempt {
		t.Helper()
		attempts := settledAttempts(t, builds, "the mention of "+target, `
			select state, coalesce(error, ''), coalesce(session_id, ''), envelope_id is not null
			from comment_deliveries where comment_id = $1 order by attempt
		`, comment)
		if len(attempts) != 1 {
			t.Fatalf("the mention of %s has attempts %v, want one", target, attempts)
		}
		return attempts[0]
	}

	// This tree's rows: sent to the agent's session, which the previous build serves as they are.
	currentKey, currentMessage, currentComment := sendBoth(current)
	if got := mentionRow(currentComment); got != (unheldRoleAttempt{State: "sent", Session: agent, Envelope: true}) {
		t.Errorf("the %s records the mention of %s as %v, want it sent to %s", builds.currentName(), target, got, agent)
	}
	for _, p := range []*dispatchProcess{current, previous} {
		if got := messageDeliveriesOn(t, p, currentKey, currentMessage); len(got) != 1 || got[0].State != "sent" || got[0].SessionID != agent {
			t.Errorf("the %s serves the %s's message to %s as %+v, want one attempt sent to %s",
				builds.buildName(p), builds.currentName(), target, got, agent)
		}
	}
	if got := listener.sent(); len(got) != 2 || got[0] != agent || got[1] != agent {
		t.Errorf("the listener took sends to %q, want the %s's message and mention, each to %s", got, builds.currentName(), agent)
	}

	// The agent's daemon answers this tree's attempt as the agent, through the previous build.
	reply := previous.send(t, http.MethodPost, "/api/v1/messages/"+currentMessage+"/reply", jsonBody(t, map[string]any{
		"actor": map[string]string{"kind": "session", "id": agent}, "attempt": 1, "body": "I did.",
	}), http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}})
	if reply.status != http.StatusCreated {
		t.Errorf("the %s answered the agent's reply to the %s's attempt %s, want 201", builds.previousName(), builds.currentName(), reply)
	}
	for _, p := range []*dispatchProcess{current, previous} {
		if got := messageDeliveriesOn(t, p, currentKey, currentMessage); len(got) != 1 || got[0].ReplyID == nil {
			t.Errorf("the %s serves the %s's message after the agent's reply as %+v, want its attempt answered",
				builds.buildName(p), builds.currentName(), got)
		}
	}

	// The previous build's rows: the message queued by Dispatch for the session, the mention failed,
	// which this tree serves as they are.
	previousKey, previousMessage, previousComment := sendBoth(previous)
	if got := mentionRow(previousComment); got != (unheldRoleAttempt{State: "failed", Error: "no live session " + agent}) {
		t.Errorf("the %s records the mention of %s as %v, want it failed with no live session", builds.previousName(), target, got)
	}
	for _, p := range []*dispatchProcess{previous, current} {
		if got := messageDeliveriesOn(t, p, previousKey, previousMessage); len(got) != 1 || got[0].State != "queued" || got[0].SessionID != agent {
			t.Errorf("the %s serves the %s's message to %s as %+v, want one attempt queued for %s",
				builds.buildName(p), builds.previousName(), target, got, agent)
		}
	}
	if got := listener.sent(); len(got) != 2 {
		t.Errorf("the listener took sends to %q, want only the %s's two: the %s sends nothing to a session its read names no record of",
			got, builds.currentName(), builds.previousName())
	}
}
