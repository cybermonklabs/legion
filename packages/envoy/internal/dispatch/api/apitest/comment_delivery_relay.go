//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// MentionListener is an Envoy with the sessions s1, s2 and s3 and some roles, whose sends and lookups a test can
// hold.
type MentionListener struct {
	*envoytest.Envoy

	mu      sync.Mutex
	held    map[string]chan struct{}
	lookups map[string]chan struct{}
	stalls  map[string]*mentionStall
	answers map[string]*mentionStall
	arrived chan string
}

type mentionStall struct {
	reached chan struct{}
	release chan struct{}
}

func NewMentionListener(t *testing.T) *MentionListener {
	t.Helper()
	l := &MentionListener{
		Envoy: envoytest.New(t,
			envoytest.Live("s1", "planner", "steer", "btw"), envoytest.Live("s2", "reviewer", "steer"), envoytest.Live("s3", "tester", "steer")),
		held: map[string]chan struct{}{}, lookups: map[string]chan struct{}{},
		stalls: map[string]*mentionStall{}, answers: map[string]*mentionStall{}, arrived: make(chan string, 64),
	}
	l.Envoy.Hold("reviewer", "s1")
	l.Envoy.Hold("legion-test-reviewer", "s1")
	l.AnswerRole("lapsed", func(w http.ResponseWriter, _ *http.Request) {
		envoytest.WriteJSON(w, http.StatusNotFound, map[string]string{
			"error": "holder ses_gone of role lapsed is gone", "reason": "holder_lapsed", "holder": "ses_gone", "holder_state": "gone",
		})
	})
	l.AnswerRole("unreadable", func(w http.ResponseWriter, _ *http.Request) {
		envoytest.WriteJSON(w, http.StatusInternalServerError, map[string]string{
			"error": "envoy: the claim record of role unreadable is unreadable: decode role claim",
		})
	})
	l.AnswerRole("broken", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) })
	l.AnswerRole("garbled", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"role":`)) })
	l.Before(func(ctx context.Context, call envoytest.Call) error {
		switch call.Ask {
		case envoytest.AskPresent, envoytest.AskRead:
			for _, session := range call.Sessions {
				if err := awaitGate(ctx, l.gateOf(l.lookups, session)); err != nil {
					return err
				}
			}
		case envoytest.AskResolve, envoytest.AskRoleSend:
			return l.take(l.stalls, call.Send.Session).await(ctx)
		}
		return nil
	})
	l.Landed(func(ctx context.Context, send envoytest.Send) error {
		l.arrived <- send.Session
		if err := l.take(l.answers, send.Session).await(ctx); err != nil {
			return err
		}
		return awaitGate(ctx, l.gateOf(l.held, send.Session))
	})
	return l
}

func (l *MentionListener) gateOf(gates map[string]chan struct{}, session string) <-chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	return gates[session]
}

func (l *MentionListener) take(stalls map[string]*mentionStall, session string) *mentionStall {
	l.mu.Lock()
	defer l.mu.Unlock()
	stall := stalls[session]
	delete(stalls, session)
	return stall
}

func (s *mentionStall) await(ctx context.Context) error {
	if s == nil {
		return nil
	}
	close(s.reached)
	return awaitGate(ctx, s.release)
}

func awaitGate(ctx context.Context, gate <-chan struct{}) error {
	if gate == nil {
		return nil
	}
	select {
	case <-gate:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (l *MentionListener) close(gates map[string]chan struct{}, sessions ...string) func() {
	gate := make(chan struct{})
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, session := range sessions {
		gates[session] = gate
	}
	return sync.OnceFunc(func() { close(gate) })
}

// HoldSends holds the receipt of each message for sessions until release.
func (l *MentionListener) HoldSends(sessions ...string) (release func()) {
	return l.close(l.held, sessions...)
}

// Stall holds the next message for session before Envoy takes it, which has arrived once reached closes.
func (l *MentionListener) Stall(session string) (reached <-chan struct{}, release func()) {
	return l.stall(l.stalls, session)
}

// HoldAnswer holds the receipt of the next message for session, which has landed once landed closes.
func (l *MentionListener) HoldAnswer(session string) (landed <-chan struct{}, release func()) {
	return l.stall(l.answers, session)
}

func (l *MentionListener) stall(stalls map[string]*mentionStall, session string) (reached <-chan struct{}, release func()) {
	stall := &mentionStall{reached: make(chan struct{}), release: make(chan struct{})}
	l.mu.Lock()
	defer l.mu.Unlock()
	stalls[session] = stall
	return stall.reached, sync.OnceFunc(func() { close(stall.release) })
}

// HoldLookups holds each question what session is until release.
func (l *MentionListener) HoldLookups(session string) (release func()) {
	return l.close(l.lookups, session)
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
	return testwait.Receive(t, "a mention send to land", l.arrived)
}

func (l *MentionListener) TextsTo(session string) []string {
	texts := []string{}
	for _, send := range l.SendsTo(session) {
		texts = append(texts, send.Text)
	}
	return texts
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
