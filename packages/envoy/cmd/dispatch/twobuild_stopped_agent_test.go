//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// deliveryAttempt is one delivery attempt as its row records it: the state, the failure, the
// session and whether it names an envelope.
type deliveryAttempt struct {
	State, Error, Session string
	Envelope              bool
}

func (a deliveryAttempt) String() string {
	return fmt.Sprintf("%s/%q/session %q/envelope %t", a.State, a.Error, a.Session, a.Envelope)
}

// settledAttempts waits for every attempt query reads to have left pending, and answers them in
// attempt order.
func settledAttempts(t *testing.T, builds *twoBuilds, what, query, id string) []deliveryAttempt {
	t.Helper()
	return testwait.Until(t, what+" to settle", func() ([]deliveryAttempt, bool) {
		rows, err := builds.database.Pool.Query(context.Background(), query, id)
		if err != nil {
			t.Fatalf("read %s: %v", what, err)
		}
		defer rows.Close()
		var attempts []deliveryAttempt
		for rows.Next() {
			var attempt deliveryAttempt
			if err := rows.Scan(&attempt.State, &attempt.Error, &attempt.Session, &attempt.Envelope); err != nil {
				t.Fatalf("read %s: %v", what, err)
			}
			attempts = append(attempts, attempt)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read %s: %v", what, err)
		}
		for _, attempt := range attempts {
			if attempt.State == "pending" {
				return attempts, false
			}
		}
		return attempts, len(attempts) > 0
	})
}

// ───── a stopped Legion agent whose daemon answers ──────────────────────────

// handoffListener stands in for the Envoy listener both builds deliver through (ENVOY_URL), as a
// listener of this tree answers for a stopped Legion agent whose project's daemon answers: its
// read of that session (GET /v1/registry/<id>) is the no-live-session 404 carrying handoff true
// (listenerwire.NoLiveSessionRefusal.Handoff), and it hands a send to that session to the agent's
// daemon, answering it 200 with the session as recipient and no state. A build that reads no
// handoff, as a release from before it, takes the 404 as no live session. It records the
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

// mentionDeliveriesOn is the attempts of comment id's mention as process p serves its issue's
// comments, each as state, error and session.
func mentionDeliveriesOn(t *testing.T, p *dispatchProcess, key, id string) []deliveryAttempt {
	t.Helper()
	var comments []struct {
		ID         string `json:"id"`
		Deliveries []struct {
			State     string  `json:"state"`
			Error     *string `json:"error"`
			SessionID *string `json:"session_id"`
		} `json:"deliveries"`
	}
	getJSON(t, p, "/api/v1/issues/"+key+"/comments", &comments)
	for _, comment := range comments {
		if comment.ID != id {
			continue
		}
		attempts := make([]deliveryAttempt, 0, len(comment.Deliveries))
		for _, delivery := range comment.Deliveries {
			attempt := deliveryAttempt{State: delivery.State}
			if delivery.Error != nil {
				attempt.Error = *delivery.Error
			}
			if delivery.SessionID != nil {
				attempt.Session = *delivery.SessionID
			}
			attempts = append(attempts, attempt)
		}
		return attempts
	}
	t.Fatalf("GET /api/v1/issues/%s/comments holds no comment %s", key, id)
	return nil
}

// stoppedAgentOutcome is what a build recorded for its targeted message and its mention to a
// stopped Legion agent: attempt 1 of each, as its row holds it.
type stoppedAgentOutcome struct{ message, mention deliveryAttempt }

// A targeted message and a mention to a stopped Legion agent whose daemon answers (the listener's
// session read says handoff) are recorded by each build in one of two ways, and by no other:
//
//   - handed off, as this tree records them: the listener hands each send to the agent's daemon,
//     so both are sent to the agent's session with the hand-off's envelope;
//   - not handed off, as a build that reads no handoff records them, a release from before it
//     among them: the message queued by Dispatch itself for the session, under the envelope of its
//     own copy on the session's subject, and the mention failed with no live session, with nothing
//     sent to the listener for either.
//
// This tree's own rows must be handed off. The previous build's are read first and must be one of
// the two, and the rest of the row expects what that build recorded, so it runs the same checks
// beside an earlier release and beside this tree's own build. For each build's rows:
//
//   - both builds serve them as that build wrote them, so a reader of either build reads the same;
//   - nothing is lost: the listener took exactly the sends of the rows recorded handed off, and a
//     queued message carries the envelope of the copy Dispatch stored for the session;
//   - no state is left that never ends: the reply the agent posts as its session, through the
//     other build, answers the message's attempt, sent or queued, and both builds then serve it
//     answered; a failed mention is already ended.
//
// A handed-off send carries no keep and no expiry: the listener hands it to the daemon at once,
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
	handedOff := stoppedAgentOutcome{
		message: deliveryAttempt{State: "sent", Session: agent, Envelope: true},
		mention: deliveryAttempt{State: "sent", Session: agent, Envelope: true},
	}
	notHandedOff := stoppedAgentOutcome{
		message: deliveryAttempt{State: "queued", Session: agent, Envelope: true},
		mention: deliveryAttempt{State: "failed", Error: "no live session " + agent},
	}
	oneAttempt := func(what, query, id string) deliveryAttempt {
		t.Helper()
		attempts := settledAttempts(t, builds, what, query, id)
		if len(attempts) != 1 {
			t.Fatalf("%s has attempts %v, want one", what, attempts)
		}
		return attempts[0]
	}

	wantSends := 0
	for _, row := range []struct{ writer, other *dispatchProcess }{{current, previous}, {previous, current}} {
		writer, other := row.writer, row.other
		name := builds.buildName(writer)
		key, _ := writer.createIssueIn(t, project, "Sent to a stopped agent on the "+name, "before")
		created := writer.call(t, http.MethodPost, "/api/v1/issues/"+key+"/messages",
			jsonBody(t, map[string]any{"body": "Who planned this?", "target": target, "delivery": "aside"}), http.StatusCreated)
		var posted struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(created, &posted); err != nil || posted.ID == "" {
			t.Fatalf("the %s's message to %s: %v: %s", name, target, err, created)
		}
		message := posted.ID
		comment := writer.mention(t, key, "Can the planner explain this?", target)

		// The writer's own outcome, read first: the rest of the row expects from it.
		got := stoppedAgentOutcome{
			message: oneAttempt("the "+name+"'s message to "+target, `
				select state, coalesce(error, ''), session_id, envelope_id is not null
				from message_deliveries where message_id = $1 order by attempt
			`, message),
			mention: oneAttempt("the "+name+"'s mention of "+target, `
				select state, coalesce(error, ''), coalesce(session_id, ''), envelope_id is not null
				from comment_deliveries where comment_id = $1 order by attempt
			`, comment),
		}
		switch {
		case got == handedOff:
			wantSends += 2
		case got == notHandedOff && writer == previous:
		case writer == current:
			t.Fatalf("the %s records the message to %s as %v and the mention as %v; want both handed off, %v and %v",
				name, target, got.message, got.mention, handedOff.message, handedOff.mention)
		default:
			t.Fatalf("the %s records the message to %s as %v and the mention as %v; want both handed off, %v and %v, or not handed off, %v and %v",
				name, target, got.message, got.mention, handedOff.message, handedOff.mention, notHandedOff.message, notHandedOff.mention)
		}
		t.Logf("the %s records the message to %s as %v and the mention as %v", name, target, got.message, got.mention)

		// Nothing is lost: the listener took exactly the sends of the rows handed off so far.
		if sends := listener.sent(); len(sends) != wantSends {
			t.Errorf("after the %s's message and mention the listener took sends to %q, want %d: one for each send recorded handed off",
				name, sends, wantSends)
		}
		// Both builds serve the writer's rows as the writer wrote them.
		for _, reader := range []*dispatchProcess{writer, other} {
			served := messageDeliveriesOn(t, reader, key, message)
			if len(served) != 1 || served[0].State != got.message.State || served[0].SessionID != got.message.Session {
				t.Errorf("the %s serves the %s's message to %s as %+v, want one attempt %s to %q",
					builds.buildName(reader), name, target, served, got.message.State, got.message.Session)
			}
			want := got.mention
			want.Envelope = false
			if served := mentionDeliveriesOn(t, reader, key, comment); len(served) != 1 || served[0] != want {
				t.Errorf("the %s serves the %s's mention of %s as %v, want one attempt %v",
					builds.buildName(reader), name, target, served, want)
			}
		}
		// No state is left that never ends: the agent's reply through the other build answers the
		// message's attempt, and both builds serve it answered.
		reply := other.send(t, http.MethodPost, "/api/v1/messages/"+message+"/reply", jsonBody(t, map[string]any{
			"actor": map[string]string{"kind": "session", "id": agent}, "attempt": 1, "body": "I did.",
		}), http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}})
		if reply.status != http.StatusCreated {
			t.Errorf("the %s answered the agent's reply to the %s's attempt %s, want 201", builds.buildName(other), name, reply)
		}
		for _, reader := range []*dispatchProcess{writer, other} {
			if served := messageDeliveriesOn(t, reader, key, message); len(served) != 1 || served[0].ReplyID == nil {
				t.Errorf("the %s serves the %s's message after the agent's reply as %+v, want its attempt answered",
					builds.buildName(reader), name, served)
			}
		}
	}
}
