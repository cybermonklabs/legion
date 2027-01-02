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
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type deliveryAttempt struct {
	State, Error, Session string
	Envelope              bool
}

func (a deliveryAttempt) String() string {
	return fmt.Sprintf("%s/%q/session %q/envelope %t", a.State, a.Error, a.Session, a.Envelope)
}

func settledAttempts(t *testing.T, builds *twoBuilds, what, query, id string) []deliveryAttempt {
	t.Helper()
	ctx := testwait.Context(t)
	return testwait.Until(t, what+" to settle", func() ([]deliveryAttempt, bool) {
		rows, err := builds.database.Pool.Query(ctx, query, id)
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

type handoffListener struct {
	*httptest.Server

	mu    sync.Mutex
	sends []string
}

func startHandoffListener(t *testing.T) *handoffListener {
	t.Helper()
	listener := &handoffListener{}
	stand := envoytest.New(t)
	stand.Anyone(func(id string) envoytest.Session {
		stopped := envoytest.Stopped(id, id, time.Now().Add(-time.Hour))
		stopped.HandsOff = true
		return stopped
	})
	stand.Before(func(_ context.Context, call envoytest.Call) error {
		if call.Ask == envoytest.AskResolve {
			listener.took(call.Send.Session)
		}
		return nil
	})
	listener.Server = httptest.NewServer(apitest.EachBuildsEnvoy(stand, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
			count := listener.took(input.TargetSession)
			_ = json.NewEncoder(w).Encode(map[string]any{"event_id": "handed-off-" + strconv.Itoa(count), "recipient": input.TargetSession})
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		}
	})))
	t.Cleanup(listener.Close)
	return listener
}

func (l *handoffListener) took(session string) (count int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sends = append(l.sends, session)
	return len(l.sends)
}

func (l *handoffListener) sent() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string{}, l.sends...)
}

type servedDelivery struct {
	Attempt   int     `json:"attempt"`
	SessionID string  `json:"session_id"`
	State     string  `json:"state"`
	ReplyID   *string `json:"reply_id"`
}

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

type servedMention struct {
	attempt  deliveryAttempt
	answered bool
}

func mentionDeliveriesOn(t *testing.T, p *dispatchProcess, key, id string) []servedMention {
	t.Helper()
	var comments []struct {
		ID         string `json:"id"`
		Deliveries []struct {
			State     string  `json:"state"`
			Error     *string `json:"error"`
			SessionID *string `json:"session_id"`
			ReplyID   *string `json:"reply_id"`
		} `json:"deliveries"`
	}
	getJSON(t, p, "/api/v1/issues/"+key+"/comments", &comments)
	for _, comment := range comments {
		if comment.ID != id {
			continue
		}
		attempts := make([]servedMention, 0, len(comment.Deliveries))
		for _, delivery := range comment.Deliveries {
			attempt := servedMention{attempt: deliveryAttempt{State: delivery.State}, answered: delivery.ReplyID != nil}
			if delivery.Error != nil {
				attempt.attempt.Error = *delivery.Error
			}
			if delivery.SessionID != nil {
				attempt.attempt.Session = *delivery.SessionID
			}
			attempts = append(attempts, attempt)
		}
		return attempts
	}
	t.Fatalf("GET /api/v1/issues/%s/comments holds no comment %s", key, id)
	return nil
}

type stoppedAgentOutcome struct{ message, mention deliveryAttempt }

func TestTwoBuildsReadEachOthersSendsToAStoppedLegionAgent(t *testing.T) {
	t.Parallel()
	listener := startHandoffListener(t)
	builds := newTwoBuilds(t)
	previousWritesComments := builds.previousWritesComments(t)
	dispatchSlots.reserve(t, 2)
	env := apitest.EachBuildsSettings(listener.URL)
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
	const messageAttempts = `
		select state, coalesce(error, ''), session_id, envelope_id is not null
		from message_deliveries where message_id = $1 order by attempt`
	const commentAttempts = `
		select state, coalesce(error, ''), coalesce(session_id, ''), envelope_id is not null
		from comment_deliveries where comment_id = $1 order by attempt`
	writesComments := map[*dispatchProcess]bool{previous: previousWritesComments, current: true}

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
		asComment := writesComments[writer]

		messageQuery := messageAttempts
		if asComment {
			messageQuery = commentAttempts
		}
		got := stoppedAgentOutcome{
			message: oneAttempt("the "+name+"'s message to "+target, messageQuery, message),
			mention: oneAttempt("the "+name+"'s mention of "+target, commentAttempts, comment),
		}
		if !asComment {
			if twin := oneAttempt("the comment twin of the "+name+"'s message to "+target, commentAttempts, message); twin != got.message {
				t.Errorf("the comment twin of the %s's message to %s holds the attempt %v, and the message %v: want the bridge to carry the attempt as the message holds it",
					name, target, twin, got.message)
			}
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

		if sends := listener.sent(); len(sends) != wantSends {
			t.Errorf("after the %s's message and mention the listener took sends to %q, want %d: one for each send recorded handed off",
				name, sends, wantSends)
		}
		for _, reader := range []*dispatchProcess{writer, other} {
			if asComment {
				want := got.message
				want.Envelope = false
				if served := mentionDeliveriesOn(t, reader, key, message); len(served) != 1 || served[0].attempt != want {
					t.Errorf("the %s serves the %s's message to %s, stored as a comment, as %v, want one attempt %v",
						builds.buildName(reader), name, target, served, want)
				}
			} else {
				served := messageDeliveriesOn(t, reader, key, message)
				if len(served) != 1 || served[0].State != got.message.State || served[0].SessionID != got.message.Session {
					t.Errorf("the %s serves the %s's message to %s as %+v, want one attempt %s to %q",
						builds.buildName(reader), name, target, served, got.message.State, got.message.Session)
				}
			}
			want := got.mention
			want.Envelope = false
			if served := mentionDeliveriesOn(t, reader, key, comment); len(served) != 1 || served[0].attempt != want {
				t.Errorf("the %s serves the %s's mention of %s as %v, want one attempt %v",
					builds.buildName(reader), name, target, served, want)
			}
		}
		replyPath := "/api/v1/messages/" + message + "/reply"
		answer := map[string]any{"actor": map[string]string{"kind": "session", "id": agent}, "attempt": 1, "body": "I did."}
		if asComment {
			replyPath = "/api/v1/comments/" + message + "/reply"
			answer["target"] = target
		}
		reply := other.send(t, http.MethodPost, replyPath, jsonBody(t, answer), http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}})
		if reply.status != http.StatusCreated {
			t.Errorf("the %s answered the agent's reply to the %s's attempt at %s %s, want 201", builds.buildName(other), name, replyPath, reply)
		}
		for _, reader := range []*dispatchProcess{writer, other} {
			if asComment {
				if served := mentionDeliveriesOn(t, reader, key, message); len(served) != 1 || !served[0].answered {
					t.Errorf("the %s serves the %s's message, stored as a comment, after the agent's reply as %+v, want its attempt answered",
						builds.buildName(reader), name, served)
				}
				continue
			}
			if served := messageDeliveriesOn(t, reader, key, message); len(served) != 1 || (served[0].ReplyID != nil) != (reader == current) {
				t.Errorf("the %s serves the %s's message after the agent's reply as %+v, want one attempt, answered on the current build alone",
					builds.buildName(reader), name, served)
			}
		}
	}
}
