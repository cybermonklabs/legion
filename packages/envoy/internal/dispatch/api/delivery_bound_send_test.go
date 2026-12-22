package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// resumeSend is one send the bound-send tests' listener answered: the key, the session and the
// urgency it carried.
type resumeSend struct {
	key, target, urgency string
}

// resumeListener is the Envoy listener the bound-send tests send through: one live session, s1,
// that takes every mode and holds role:reviewer, and a record of every send it answered.
type resumeListener struct {
	server *httptest.Server
	mu     sync.Mutex
	sends  []resumeSend
}

func startResumeListener(t *testing.T) *resumeListener {
	t.Helper()
	listener := &resumeListener{}
	listener.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const session = `{"session_id":"s1","title":"planner","roles":["reviewer"],"capabilities":["btw","aside","steer"]}`
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			_, _ = w.Write([]byte(session))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/roles/reviewer":
			_, _ = w.Write([]byte(`{"role":"reviewer","holder":"s1","title":"planner","capabilities":["btw","aside","steer"]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte("[" + session + "]"))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var request struct {
				TargetSession  string `json:"target_session"`
				IdempotencyKey string `json:"idempotency_key"`
				Urgency        string `json:"urgency"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode a send: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			listener.mu.Lock()
			listener.sends = append(listener.sends, resumeSend{
				key: request.IdempotencyKey, target: request.TargetSession, urgency: request.Urgency,
			})
			listener.mu.Unlock()
			_, _ = w.Write([]byte(`{"event_id":"resume-envelope","recipient":"` + request.TargetSession + `"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	testcleanup.Add(t, listener.server.Close)
	return listener
}

// answered is every send the listener has answered since the last forget.
func (l *resumeListener) answered() []resumeSend {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.sends)
}

// forget drops what the listener has answered, so a test counts only what follows.
func (l *resumeListener) forget() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sends = nil
}

// strandStoredAttempt sets attempt 1 of the post back to pending, as a process that died between
// its claim and its settle leaves it, claimed and created age ago (`null` claims nothing).
func strandStoredAttempt(t *testing.T, database *store.Store, id, claimed, created string) {
	t.Helper()
	tag, err := database.Pool.Exec(context.Background(), `
		update comment_deliveries
		set state = 'pending', envelope_id = null, error = null, duplicate = false,
		    claimed_at = now() - `+claimed+`::interval, created_at = now() - `+created+`::interval
		where comment_id = $1 and attempt = 1
	`, id)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("strand attempt 1 of %s: %v (%d rows)", id, err, tag.RowsAffected())
	}
}

// attemptStates is every attempt of the post, in order, as "<attempt>:<state>".
func attemptStates(t *testing.T, database *store.Store, id string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select attempt::text || ':' || state from comment_deliveries where comment_id = $1 order by attempt
	`, id)
	if err != nil {
		t.Fatalf("read the attempts of %s: %v", id, err)
	}
	defer rows.Close()
	var states []string
	for rows.Next() {
		var state string
		if err := rows.Scan(&state); err != nil {
			t.Fatalf("read an attempt of %s: %v", id, err)
		}
		states = append(states, state)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the attempts of %s: %v", id, err)
	}
	return states
}

// The urgency a targeted message was sent with lives on its attempt row
// (comment_deliveries.urgency), and the send that takes the attempt reads it from there. The
// relay therefore carries no urgency of its own - it is handed the intent and the attempt's
// number and nothing else - and a stranded urgent message it takes still reaches the listener as
// urgent, not as a plain steer. The delivery sweep sends nothing at all now
// (settleOwedDeliveries): the attempts that can be sent are the relay's (dispatch://INFRA-7343,
// W6), so what this row drives is that relay.
func TestTheRelaySendsAStrandedAttemptWithTheUrgencyItRecorded(t *testing.T) {
	t.Parallel()
	listener := startResumeListener(t)
	// No relay beside the server: this test strands the attempt and relays it itself, so the one
	// send it reads is the relay's of that attempt (dispatch://INFRA-7343).
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.server.URL})
	issue := createInteractionIssue(t, handler, "TEST", "Stranded and urgent", "before")
	stranded := createIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "Stranded, and urgent", "target": "session:s1", "delivery": "steer", "urgency": "high",
	}, "alice")
	strandStoredAttempt(t, database, stranded.ID, "'2 minutes'", "'2 minutes'")
	listener.forget()

	relaySeededIntents(t, served, database, stranded.ID)

	want := resumeSend{key: model.CommentMentionIdempotencyKey(stranded.ID, "session:s1", "steer"), target: "s1", urgency: "high"}
	if sends := listener.answered(); len(sends) != 1 || sends[0] != want {
		t.Fatalf("the relay sent %#v, want exactly %#v: the urgency the attempt recorded", sends, want)
	}
	if states := attemptStates(t, database, stranded.ID); !slices.Equal(states, []string{"1:sent"}) {
		t.Fatalf("attempts = %v, want attempt 1 alone, sent", states)
	}
}

// A person's Retry in the same mode, once the claim on a stranded attempt has lapsed, resumes that
// attempt under its own number and key - the send the delivery sweep would have made - so it must
// carry the urgency the attempt recorded, as the sweep's does. A Retry that opens an attempt of
// its own instead - in another mode, or beside a sender still holding the stranded one - is a new
// send of the person's, which asked for no urgency.
func TestARetryCarriesTheUrgencyOfTheAttemptItResumesAndNoneOnANewAttempt(t *testing.T) {
	t.Parallel()
	listener := startResumeListener(t)
	handler, database, _ := newTestServer(t, testServerOptions{envoyURL: listener.server.URL, relay: true})
	issue := createInteractionIssue(t, handler, "TEST", "Urgent retries", "before")
	urgent := func(body string) model.Message {
		t.Helper()
		return createIssueMessage(t, handler, issue.Key, map[string]any{
			"body": body, "target": "session:s1", "delivery": "steer", "urgency": "high",
		}, "alice")
	}
	for _, test := range []struct {
		name, claimed, delivery string
		wantAttempt             int
		wantSend                func(model.Message) resumeSend
	}{
		{
			name: "a same-mode Retry of a lapsed attempt resumes it", claimed: "'2 minutes'", delivery: "steer",
			wantAttempt: 1,
			wantSend: func(m model.Message) resumeSend {
				return resumeSend{key: model.CommentMentionIdempotencyKey(m.ID, "session:s1", "steer"), target: "s1", urgency: "high"}
			},
		},
		{
			name: "a Retry in another mode opens a new attempt", claimed: "'2 minutes'", delivery: "btw",
			wantAttempt: 2,
			wantSend: func(m model.Message) resumeSend {
				return resumeSend{key: model.CommentMentionIdempotencyKey(m.ID, "session:s1", "btw"), target: "s1"}
			},
		},
		{
			name: "a Retry beside a live claim opens a new attempt", claimed: "'0 seconds'", delivery: "steer",
			wantAttempt: 2,
			wantSend: func(m model.Message) resumeSend {
				return resumeSend{key: model.CommentMentionIdempotencyKey(m.ID, "session:s1", "steer"), target: "s1"}
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			message := urgent(test.name)
			strandStoredAttempt(t, database, message.ID, test.claimed, "'2 minutes'")
			// The attempt goes back to pending with its intent, as the sender that died between
			// its send and its settle left both (Decision 1): a same-mode Retry re-arms that very
			// intent, and a Retry that opens an attempt of its own leaves it behind the newer one
			// (dispatch://INFRA-7343).
			strandIntentsForARetry(t, database, message.ID)
			listener.forget()

			retry := dispatchRequest(t, handler, http.MethodPost, "/api/v1/messages/"+message.ID+"/deliveries",
				map[string]any{"delivery": test.delivery}, "alice")
			if retry.Code != http.StatusCreated {
				t.Fatalf("retry: status=%d body=%s", retry.Code, retry.Body.String())
			}
			wakeTheRelay(t, database)
			// The Retry commits the attempt's delivery intent and sends nothing itself; the relay
			// sends it, and the request answers it pending where the relay had not settled it
			// within the request's second (spec R5), so the state is read off the settled row
			// (dispatch://INFRA-7343).
			if attempt := decodeBody[model.MessageDelivery](t, retry); attempt.Attempt != test.wantAttempt {
				t.Fatalf("retry = attempt %d, want attempt %d", attempt.Attempt, test.wantAttempt)
			}
			if state := awaitAttemptSettled(t, database, message.ID, "", test.wantAttempt); state != "sent" {
				t.Fatalf("retry = attempt %d %s, want attempt %d sent", test.wantAttempt, state, test.wantAttempt)
			}
			want := test.wantSend(message)
			if sends := listener.answered(); len(sends) != 1 || sends[0] != want {
				t.Fatalf("retry sent %#v, want exactly %#v", sends, want)
			}
		})
	}
}
