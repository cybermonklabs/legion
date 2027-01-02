//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const senderTestSessions = `[{"session_id":"s1","title":"planner","capabilities":["steer","btw"]},` +
	`{"session_id":"s2","title":"reviewer","capabilities":["steer"]},` +
	`{"session_id":"s3","title":"tester","capabilities":["steer"]}]`

type MentionListener struct {
	Mu              sync.Mutex
	sends           []MentionListenerSend
	held            map[string]chan struct{}
	HeldLookups     map[string]chan struct{}
	Refused         map[string]struct{}
	stalls          map[string]*mentionStall
	answers         map[string]*mentionStall
	dedupe          bool
	Delivered       map[string]struct{}
	Landed          func(MentionListenerSend)
	arrived         chan string
	lookupsHeld     int
	LookupsAnswered int
}

type mentionStall struct {
	reached chan struct{}
	release chan struct{}
}

type MentionListenerSend struct {
	Session, Role, Body, Payload, Key string
	Duplicate                         bool
}

func (s MentionListenerSend) Is(session, body string) bool {
	return s.Session == session && s.Body == body
}

func NewMentionListener(t *testing.T) (*httptest.Server, *MentionListener) {
	t.Helper()
	return NewMentionListenerOn(t, time.Now)
}

func NewMentionListenerOn(t *testing.T, now func() time.Time) (*httptest.Server, *MentionListener) {
	t.Helper()
	state := &MentionListener{
		held: map[string]chan struct{}{}, HeldLookups: map[string]chan struct{}{},
		Refused:   map[string]struct{}{},
		stalls:    map[string]*mentionStall{},
		answers:   map[string]*mentionStall{},
		Delivered: map[string]struct{}{},
		arrived:   make(chan string, 64),
	}
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			state.Mu.Lock()
			gate := state.HeldLookups[r.URL.Path]
			if gate != nil {
				state.lookupsHeld++
			}
			state.Mu.Unlock()
			if gate != nil {
				heldDone := func() {
					state.Mu.Lock()
					defer state.Mu.Unlock()
					state.lookupsHeld--
				}
				select {
				case <-gate:
				case <-r.Context().Done():
					heldDone()
					return
				}
				heldDone()
			}
			defer func() {
				state.Mu.Lock()
				defer state.Mu.Unlock()
				state.LookupsAnswered++
			}()
		}
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
			WriteSessionRecordAt(t, w, senderTestSessions, strings.TrimPrefix(r.URL.Path, "/v1/registry/"), now())
		case r.Method == http.MethodGet && r.URL.Path == "/v1/roles/reviewer":
			_, _ = w.Write([]byte(`{"role":"reviewer","holder":"s1","title":"planner","capabilities":["steer"]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/roles/legion-test-reviewer":
			_, _ = w.Write([]byte(`{"role":"legion-test-reviewer","holder":"s1","title":"planner","capabilities":["steer"]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/roles/unheld":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"no holder for role unheld","reason":"unclaimed"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/roles/lapsed":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"holder ses_gone of role lapsed is gone","reason":"holder_lapsed","holder":"ses_gone","holder_state":"gone"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/roles/unreadable":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"envoy: the claim record of role unreadable is unreadable: decode role claim"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/roles/broken":
			w.WriteHeader(http.StatusServiceUnavailable)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/roles/garbled":
			_, _ = w.Write([]byte(`{"role":`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(senderTestSessions))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var request struct {
				TargetSession  string `json:"target_session"`
				Role           string `json:"role"`
				Message        string `json:"message"`
				Payload        string `json:"payload"`
				IdempotencyKey string `json:"idempotency_key"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode mention send: %v", err)
			}
			state.Mu.Lock()
			stall := state.stalls[request.TargetSession]
			delete(state.stalls, request.TargetSession)
			state.Mu.Unlock()
			if stall != nil {
				close(stall.reached)
				select {
				case <-stall.release:
				case <-r.Context().Done():
					return
				}
			}
			state.Mu.Lock()
			_, refused := state.Refused[request.TargetSession]
			repeat := false
			if state.dedupe && !refused {
				frame := request.TargetSession + " " + request.IdempotencyKey
				_, repeat = state.Delivered[frame]
				state.Delivered[frame] = struct{}{}
			}
			landedSend := MentionListenerSend{
				Session: request.TargetSession, Role: request.Role, Body: request.Message, Payload: request.Payload,
				Key: request.IdempotencyKey, Duplicate: repeat,
			}
			state.sends = append(state.sends, landedSend)
			if state.Landed != nil && !refused && !repeat {
				state.Landed(landedSend)
			}
			gate := state.held[request.TargetSession]
			answer := state.answers[request.TargetSession]
			delete(state.answers, request.TargetSession)
			state.Mu.Unlock()
			state.arrived <- request.TargetSession
			if answer != nil {
				close(answer.reached)
				select {
				case <-answer.release:
				case <-r.Context().Done():
					return
				}
			}
			if gate != nil {
				select {
				case <-gate:
				case <-r.Context().Done():
					return
				}
			}
			if refused {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"error":"the recipient's host refused the frame"}`))
				return
			}
			if repeat {
				_, _ = w.Write([]byte(`{"event_id":"mention-envelope","recipient":"` +
					request.TargetSession + `","duplicate":true}`))
				return
			}
			_, _ = w.Write([]byte(`{"event_id":"mention-envelope","recipient":"` + request.TargetSession + `"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	testcleanup.Add(t, listener.Close)
	return listener, state
}

func (l *MentionListener) Hold(sessions ...string) func() {
	gate := make(chan struct{})
	l.Mu.Lock()
	for _, session := range sessions {
		l.held[session] = gate
	}
	l.Mu.Unlock()
	return sync.OnceFunc(func() { close(gate) })
}

func (l *MentionListener) HoldAnswer(session string) (landed <-chan struct{}, release func()) {
	answer := &mentionStall{reached: make(chan struct{}), release: make(chan struct{})}
	l.Mu.Lock()
	l.answers[session] = answer
	l.Mu.Unlock()
	return answer.reached, sync.OnceFunc(func() { close(answer.release) })
}

func (l *MentionListener) DropRepeats() {
	l.Mu.Lock()
	defer l.Mu.Unlock()
	l.dedupe = true
}

func (l *MentionListener) Stall(session string) (reached <-chan struct{}, release func()) {
	stall := &mentionStall{reached: make(chan struct{}), release: make(chan struct{})}
	l.Mu.Lock()
	l.stalls[session] = stall
	l.Mu.Unlock()
	return stall.reached, sync.OnceFunc(func() { close(stall.release) })
}

func (l *MentionListener) HoldLookups(path string) func() {
	gate := make(chan struct{})
	l.Mu.Lock()
	l.HeldLookups[path] = gate
	l.Mu.Unlock()
	return sync.OnceFunc(func() { close(gate) })
}

func ListenerLookupPath(target string) string {
	if role, isRole := strings.CutPrefix(target, "role:"); isRole {
		return "/v1/roles/" + role
	}
	return "/v1/registry/" + strings.TrimPrefix(target, "session:")
}

const PastAnyRun = 24 * time.Hour

func PostMentionedCommentInBackground(
	t *testing.T, handler http.Handler, issueKey string, input map[string]any,
) <-chan *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(input)
	if err != nil {
		t.Fatalf("encode the comment: %v", err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/issues/"+issueKey+"/comments", strings.NewReader(string(body)))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", "alice")
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		answered <- response
	}()
	return answered
}

func (l *MentionListener) AwaitSend(t *testing.T) string {
	t.Helper()
	return testwait.Receive(t, "a mention send to reach the listener", l.arrived)
}

func (l *MentionListener) Sent() []MentionListenerSend {
	l.Mu.Lock()
	defer l.Mu.Unlock()
	return slices.Clone(l.sends)
}

func (l *MentionListener) BodiesTo(session string) []string {
	bodies := []string{}
	for _, send := range l.Sent() {
		if send.Session == session {
			bodies = append(bodies, send.Body)
		}
	}
	return bodies
}

func AllSent(attempts []model.CommentDelivery) bool {
	for _, attempt := range attempts {
		if attempt.State != "sent" {
			return false
		}
	}
	return len(attempts) > 0
}

func PostMentionOfS1(t *testing.T, handler http.Handler, issueKey, body string) string {
	t.Helper()
	return DecodeMentionedComment(t, PostMentionedComment(t, handler, issueKey, map[string]any{
		"body": body, "mentions": []map[string]any{{"target": "session:s1"}},
	})).ID
}

func AsAnOlderBuildsAttempts(t *testing.T, database *store.Store, commentID string, age time.Duration) {
	t.Helper()
	anOlderBuildsAttempts(t, database, commentID, 0, age)
}

func AsAnOlderBuildsAttempt(t *testing.T, database *store.Store, commentID string, attempt int, age time.Duration) {
	t.Helper()
	anOlderBuildsAttempts(t, database, commentID, attempt, age)
}

func anOlderBuildsAttempts(t *testing.T, database *store.Store, commentID string, attempt int, age time.Duration) {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, storetest.LeaveTheQueueSQL+`where comment_id = $1 and ($2 = 0 or attempt = $2)`, commentID, attempt); err != nil {
		t.Fatalf("take the attempts of comment %s out of the queue: %v", commentID, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		delete from delivery_intents
		where post_kind = 'comment' and post_id = $1 and ($2 = 0 or attempt = $2)
	`, commentID, attempt); err != nil {
		t.Fatalf("drop the delivery intents of comment %s: %v", commentID, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		update comment_deliveries
		set claimed_at = null, created_at = created_at - make_interval(secs => $2)
		where comment_id = $1 and state = 'pending' and ($3 = 0 or attempt = $3)
	`, commentID, age.Seconds(), attempt); err != nil {
		t.Fatalf("take the claims of comment %s's attempts: %v", commentID, err)
	}
}

func UnclaimedSettled(t *testing.T, database *store.Store, commentID, target string, attempt int) bool {
	t.Helper()
	var unclaimed bool
	if err := database.Pool.QueryRow(context.Background(), `
		select state <> 'pending' and claimed_at is null from comment_deliveries
		where comment_id = $1 and target = $2 and attempt = $3
	`, commentID, target, attempt).Scan(&unclaimed); err != nil {
		t.Fatalf("read attempt %d of %s for %s: %v", attempt, commentID, target, err)
	}
	return unclaimed
}
