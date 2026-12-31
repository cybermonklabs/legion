package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const senderTestSessions = `[{"session_id":"s1","title":"planner","capabilities":["steer","btw"]},` +
	`{"session_id":"s2","title":"reviewer","capabilities":["steer"]},` +
	`{"session_id":"s3","title":"tester","capabilities":["steer"]}]`

type mentionListener struct {
	mu              sync.Mutex
	sends           []mentionListenerSend
	held            map[string]chan struct{}
	heldLookups     map[string]chan struct{}
	refused         map[string]struct{}
	stalls          map[string]*mentionStall
	answers         map[string]*mentionStall
	dedupe          bool
	delivered       map[string]struct{}
	landed          func(mentionListenerSend)
	arrived         chan string
	lookupsHeld     int
	lookupsAnswered int
}

type mentionStall struct {
	reached chan struct{}
	release chan struct{}
}

type mentionListenerSend struct {
	session, body, key string
	duplicate          bool
}

func (s mentionListenerSend) is(session, body string) bool {
	return s.session == session && s.body == body
}

func newMentionListener(t *testing.T) (*httptest.Server, *mentionListener) {
	t.Helper()
	return newMentionListenerOn(t, time.Now)
}

func newMentionListenerOn(t *testing.T, now func() time.Time) (*httptest.Server, *mentionListener) {
	t.Helper()
	state := &mentionListener{
		held: map[string]chan struct{}{}, heldLookups: map[string]chan struct{}{},
		refused:   map[string]struct{}{},
		stalls:    map[string]*mentionStall{},
		answers:   map[string]*mentionStall{},
		delivered: map[string]struct{}{},
		arrived:   make(chan string, 64),
	}
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			state.mu.Lock()
			gate := state.heldLookups[r.URL.Path]
			if gate != nil {
				state.lookupsHeld++
			}
			state.mu.Unlock()
			if gate != nil {
				heldDone := func() {
					state.mu.Lock()
					defer state.mu.Unlock()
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
				state.mu.Lock()
				defer state.mu.Unlock()
				state.lookupsAnswered++
			}()
		}
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
			writeSessionRecordAt(t, w, senderTestSessions, strings.TrimPrefix(r.URL.Path, "/v1/registry/"), now())
		case r.Method == http.MethodGet && r.URL.Path == "/v1/roles/reviewer":
			_, _ = w.Write([]byte(`{"role":"reviewer","holder":"s1","title":"planner","capabilities":["steer"]}`))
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
				Message        string `json:"message"`
				IdempotencyKey string `json:"idempotency_key"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode mention send: %v", err)
			}
			state.mu.Lock()
			stall := state.stalls[request.TargetSession]
			delete(state.stalls, request.TargetSession)
			state.mu.Unlock()
			if stall != nil {
				close(stall.reached)
				select {
				case <-stall.release:
				case <-r.Context().Done():
					return
				}
			}
			state.mu.Lock()
			_, refused := state.refused[request.TargetSession]
			repeat := false
			if state.dedupe && !refused {
				frame := request.TargetSession + " " + request.IdempotencyKey
				_, repeat = state.delivered[frame]
				state.delivered[frame] = struct{}{}
			}
			landedSend := mentionListenerSend{
				session: request.TargetSession, body: request.Message,
				key: request.IdempotencyKey, duplicate: repeat,
			}
			state.sends = append(state.sends, landedSend)
			if state.landed != nil && !refused && !repeat {
				state.landed(landedSend)
			}
			gate := state.held[request.TargetSession]
			answer := state.answers[request.TargetSession]
			delete(state.answers, request.TargetSession)
			state.mu.Unlock()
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

func (l *mentionListener) hold(sessions ...string) func() {
	gate := make(chan struct{})
	l.mu.Lock()
	for _, session := range sessions {
		l.held[session] = gate
	}
	l.mu.Unlock()
	return sync.OnceFunc(func() { close(gate) })
}

func (l *mentionListener) holdAnswer(session string) (landed <-chan struct{}, release func()) {
	answer := &mentionStall{reached: make(chan struct{}), release: make(chan struct{})}
	l.mu.Lock()
	l.answers[session] = answer
	l.mu.Unlock()
	return answer.reached, sync.OnceFunc(func() { close(answer.release) })
}

func (l *mentionListener) dropRepeats() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.dedupe = true
}

func (l *mentionListener) stall(session string) (reached <-chan struct{}, release func()) {
	stall := &mentionStall{reached: make(chan struct{}), release: make(chan struct{})}
	l.mu.Lock()
	l.stalls[session] = stall
	l.mu.Unlock()
	return stall.reached, sync.OnceFunc(func() { close(stall.release) })
}

func (l *mentionListener) holdLookups(path string) func() {
	gate := make(chan struct{})
	l.mu.Lock()
	l.heldLookups[path] = gate
	l.mu.Unlock()
	return sync.OnceFunc(func() { close(gate) })
}

func listenerLookupPath(target string) string {
	if role, isRole := strings.CutPrefix(target, "role:"); isRole {
		return "/v1/roles/" + role
	}
	return "/v1/registry/" + strings.TrimPrefix(target, "session:")
}

const pastAnyRun = 24 * time.Hour

func postMentionedCommentInBackground(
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

func (l *mentionListener) awaitSend(t *testing.T) string {
	t.Helper()
	return testwait.Receive(t, "a mention send to reach the listener", l.arrived)
}

func (l *mentionListener) sent() []mentionListenerSend {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.sends)
}

func (l *mentionListener) bodiesTo(session string) []string {
	bodies := []string{}
	for _, send := range l.sent() {
		if send.session == session {
			bodies = append(bodies, send.body)
		}
	}
	return bodies
}

func unclaimedPending(t *testing.T, database *store.Store, commentID, target string) bool {
	t.Helper()
	var unclaimed bool
	if err := database.Pool.QueryRow(context.Background(), `
		select state = 'pending' and claimed_at is null from comment_deliveries
		where comment_id = $1 and target = $2 and attempt = 1
	`, commentID, target).Scan(&unclaimed); err != nil {
		t.Fatalf("read the attempt of %s for %s: %v", commentID, target, err)
	}
	return unclaimed
}

func claimedPending(t *testing.T, database *store.Store, commentID, target string) bool {
	t.Helper()
	var claimed bool
	if err := database.Pool.QueryRow(context.Background(), `
		select state = 'pending' and not `+model.DeliveryClaimFreeSQL+` from comment_deliveries
		where comment_id = $1 and target = $2 and attempt = 1
	`, commentID, target).Scan(&claimed); err != nil {
		t.Fatalf("read the attempt of %s for %s: %v", commentID, target, err)
	}
	return claimed
}

func allSent(attempts []model.CommentDelivery) bool {
	for _, attempt := range attempts {
		if attempt.State != "sent" {
			return false
		}
	}
	return len(attempts) > 0
}

// The listener calls a mention's send makes - the recheck and the send itself, each up to the
// listener client's window - run after the comment's response. A comment mentioning three
// sessions whose sends are all held answers while they are held, with its attempts pending, and
// they settle once the sends are released. The server's clock is held (clocktest.Held), so no
// window of the listener client's ends a held send: it ends only when the test releases it, a
// comment that waited for its sends would not answer at all, and no clock decides the verdict.
// One try of the relay sends a mention and settles its attempt, on a server where every project is public. The try is
// called here and not waited for, so a try that fails shows its error.
func TestOneTryOfTheRelaySendsAMention(t *testing.T) {
	t.Parallel()
	listener := newQueueingListener(t, map[string]fakeSession{"s1": {title: "planner", capabilities: queuedModes}})
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.url})
	issue := createTestIssue(t, handler, "RELAY", "A mention to relay")
	comment := decodeMentionedComment(t, postMentionedComment(t, handler, issue, map[string]any{
		"body": "Can this ship?", "delivery": "btw", "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	if err := relayOnce(t, served, database, comment.ID); err != nil {
		t.Fatalf("relay the mention: %v", err)
	}
	attempt, err := loadCommentDelivery(t.Context(), database.Pool, comment.ID, "session:s1", 1)
	if err != nil {
		t.Fatalf("read the mention's attempt: %v", err)
	}
	if attempt.State != model.DeliveryStateSent || deref(attempt.SessionID) != "s1" || deref(attempt.EnvelopeID) != "envelope-s1" || attempt.Error != nil {
		t.Errorf("the mention's attempt = %+v, want it sent to s1 under the listener's envelope", attempt)
	}
	if sent := listener.sentTo("s1"); len(sent) != 1 {
		t.Errorf("the listener took %d sends to s1, want one: %v", len(sent), sent)
	}
}

func TestMentionSendsRunAfterTheCommentHasAnswered(t *testing.T) {
	t.Parallel()
	clock := clocktest.Held()
	listener, state := newMentionListenerOn(t, clock.Now)
	handler, database, _ := newTestServer(t, testServerOptions{envoyURL: listener.URL, clock: clock, relay: true})
	release := state.hold("s1", "s2", "s3")
	defer release()
	issue := createInteractionIssue(t, handler, "TEST", "Mentions after the answer", "before")

	answered := postMentionedCommentInBackground(t, handler, issue.Key, map[string]any{
		"body":     "All three of you.",
		"mentions": []map[string]any{{"target": "session:s1"}, {"target": "session:s2"}, {"target": "session:s3"}},
	})
	created := decodeMentionedComment(t, testwait.Receive(t,
		"the comment's answer while its three mention sends are held at the listener", answered))
	if len(created.Deliveries) != 3 {
		t.Fatalf("the create answered deliveries %#v, want the three attempts", created.Deliveries)
	}
	for _, attempt := range created.Deliveries {
		if attempt.State != "pending" || attempt.Attempt != 1 {
			t.Fatalf("the create answered attempt %#v, want attempt 1 pending", attempt)
		}
	}
	for range 3 {
		state.awaitSend(t)
	}

	release()
	settled := settledCommentDeliveries(t, database, created.ID)
	if len(settled) != 3 || !allSent(settled) {
		t.Fatalf("attempts once the sends were released = %#v, want all three sent", settled)
	}
}

// One recipient gets the comments it is mentioned in in the order they were accepted, also when
// one names it by role and the next by session: both resolve to the same session, so both copies
// go under that session's key, and the relay makes one send of a key at a time, in the owner's
// order (dispatch://INFRA-7343). While the first comment's send is held at the listener, the
// second comment's attempt waits under the claim its write committed, and no send of it is made.
//
// The server's clock is held (clocktest.Held), so no window of the listener client's ends the
// held send, or the role lookup the relay makes before it, before the test releases it: either
// cut short would leave the first comment's copy keyed by the role rather than by s1.
func TestMentionSendsReachOneRecipientInTheOrderItsCommentsWereAccepted(t *testing.T) {
	t.Parallel()
	clock := clocktest.Held()
	listener, state := newMentionListenerOn(t, clock.Now)
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL, clock: clock, relay: true})
	release := state.hold("s1")
	defer release()
	issue := createInteractionIssue(t, handler, "TEST", "Mentions in order", "before")

	first := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "first", "mentions": []map[string]any{{"target": "role:reviewer"}},
	}))
	if session := state.awaitSend(t); session != "s1" {
		t.Fatalf("the first send went to %s, want s1", session)
	}
	second := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "second", "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	if !claimedPending(t, database, second.ID, "session:s1") {
		t.Fatal("the second comment's attempt is not held while the first's send to the same session is still held")
	}
	if sent := state.sent(); len(sent) != 1 {
		t.Fatalf("sends while the first was still held = %#v, want the first alone", sent)
	}

	release()
	settledCommentDeliveries(t, database, first.ID)
	settledCommentDeliveries(t, database, second.ID)
	if sent := state.sent(); len(sent) != 2 || !sent[0].is("s1", "first") ||
		!sent[1].is("s1", "second") {
		t.Fatalf("sends = %#v, want first then second, both to s1", sent)
	}
}

// A recipient whose send is held - a slow or unanswering session - does not hold back the
// sends to anyone else: the relay makes the first send of every chain of a pass at once, so the
// held one and the other go side by side (sendChains, dispatch://INFRA-7343). Both comments are
// written before the relay beside the server starts, so one pass of it carries both: an event
// written after a pass began waits for that pass, which is the order the outbox keeps and no
// recipient's doing.
//
// The server's clock is held (clocktest.Held), so no window of the listener client's ends the
// held send before the test releases it.
func TestABlockedMentionRecipientDoesNotHoldBackAnother(t *testing.T) {
	t.Parallel()
	clock := clocktest.Held()
	listener, state := newMentionListenerOn(t, clock.Now)
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
		envoyURL: listener.URL, clock: clock,
	})
	release := state.hold("s1")
	defer release()
	issue := createInteractionIssue(t, handler, "TEST", "A slow recipient", "before")

	blocked := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "For the slow one.", "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	other := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "For the other one.", "mentions": []map[string]any{{"target": "session:s2"}},
	}))
	runRelayBeside(t, served)
	state.awaitSend(t)
	if settled := waitForCommentDeliveries(t, database, other.ID, "the other recipient's attempt sent", allSent); settled[0].SessionID == nil ||
		*settled[0].SessionID != "s2" {
		t.Fatalf("the other recipient's attempt = %#v, want it sent to s2", settled)
	}
	if attempts := waitForCommentDeliveries(t, database, blocked.ID, "the held attempt", func([]model.CommentDelivery) bool {
		return true
	}); len(attempts) != 1 || attempts[0].State != "pending" {
		t.Fatalf("the held recipient's attempt = %#v, want it still pending behind its held send", attempts)
	}

	release()
	if settled := settledCommentDeliveries(t, database, blocked.ID); !allSent(settled) {
		t.Fatalf("the held recipient's attempt once released = %#v, want it sent", settled)
	}
}

func lapsedStore(t *testing.T) (*store.Store, time.Duration) {
	t.Helper()
	lapse := claimLapseSpans * claimRunSpan(t)
	seconds := int64(lapse / time.Second)
	want := fmt.Sprintf("%d seconds", seconds)
	lapsed := storetest.Reopened(t, storetest.Open(t), func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams[model.DeliveryClaimLapseSetting] = want
	})
	var setting string
	var judged float64
	if err := lapsed.Pool.QueryRow(context.Background(), `
		select coalesce(current_setting('`+model.DeliveryClaimLapseSetting+`', true), ''),
		       extract(epoch from `+model.DeliveryClaimLapseInterval+`)::float8
	`).Scan(&setting, &judged); err != nil {
		t.Fatalf("read the claim lease back on the row's own pool: %v", err)
	}
	if setting != want || judged != float64(seconds) {
		t.Fatalf("the row's own pool reads %s = %q and judges claims on a lease of %v s, want %q and %d s",
			model.DeliveryClaimLapseSetting, setting, judged, want, seconds)
	}
	return lapsed, lapse
}

const claimLapseSpans = 4

func claimRunSpan(t *testing.T) time.Duration {
	t.Helper()
	left := pastAnyRun
	if end, bounded := testwait.GiveUpAt(t); bounded {
		left = time.Until(end)
	}
	return min((left+time.Second-1)/time.Second*time.Second, model.MentionSweepWindow/8)
}

func runOutboxBeside(t *testing.T, deps Deps, publisher outbox.Publisher) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		outbox.New(withRecipientAccess(outbox.Deps{
			Store: deps.Store, Publisher: publisher, Broker: deps.Events,
			Listen: deps.Store.Pool.Listener, Intents: relayOf(deps), Logger: deps.Logger,
		})).Run(ctx)
	}()
	testcleanup.Add(t, func() {
		cancel()
		testwait.Receive(t, "the outbox beside the test to return once cancelled", stopped)
	})
}

func ageAttempts(t *testing.T, database *store.Store, commentIDs ...string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update comment_deliveries set created_at = created_at - `+model.DeliveryClaimLapseInterval+` - interval '1 second'
		where comment_id = any($1)
	`, commentIDs); err != nil {
		t.Fatalf("age the attempts: %v", err)
	}
}

func postMentionOfS1(t *testing.T, handler http.Handler, issueKey, body string) string {
	t.Helper()
	return decodeMentionedComment(t, postMentionedComment(t, handler, issueKey, map[string]any{
		"body": body, "mentions": []map[string]any{{"target": "session:s1"}},
	})).ID
}

func asAnOlderBuildsAttempts(t *testing.T, database *store.Store, commentID string, age time.Duration) {
	t.Helper()
	anOlderBuildsAttempts(t, database, commentID, 0, age)
}

func asAnOlderBuildsAttempt(t *testing.T, database *store.Store, commentID string, attempt int, age time.Duration) {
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

// A person's Retry of a mention whose first attempt the relay has not sent opens the attempt that
// is sent: of the pending intents of one mention that share a dedupe id the relay sends the
// newest, the one the Retry added (D2's newest rule). The attempt the Retry overtook is settled
// failed as superseded with its claim given back, and the recipient is handed one copy.
//
// The relay's send of the comment before it is stalled at the listener, so the retried comment's
// intents wait behind it on the recipient's key. The listener client's window is pastTheRun, so
// that stalled send misses no window however long the row takes, and the server runs on the real
// clock: the Retry's own request waits for the relay's outcome of the attempt it opened, a wait
// a held clock would never end (awaitRelayOutcome, dispatch://INFRA-7343).
func TestARetryWhileTheFirstAttemptIsQueuedLeavesTheRecipientOneCopy(t *testing.T) {
	t.Parallel()
	listener, state := newMentionListener(t)
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{
		envoyURL: listener.URL, envoyTimeout: pastTheRun, clock: clock.Real(), relay: true,
	})
	issue := createInteractionIssue(t, handler, "TEST", "A retried mention", "before")
	reached, release := state.stall("s1")
	defer release()

	postMentionOfS1(t, handler, issue.Key, "first")
	testwait.Receive(t, "the first comment's send to reach the listener, which stalls it", reached)
	retried := postMentionOfS1(t, handler, issue.Key, "retried")
	if !claimedPending(t, database, retried, "session:s1") {
		t.Fatal("the attempt waiting behind the stalled send is not held by the claim its write committed")
	}

	retry := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+retried+"/deliveries",
		map[string]any{"delivery": "steer"}, "alice")
	if retry.Code != http.StatusCreated {
		t.Fatalf("retry the mention: status=%d body=%s", retry.Code, retry.Body.String())
	}

	release()
	settled := settledCommentDeliveries(t, database, retried)
	if len(settled) != 2 || settled[0].Attempt != 1 || settled[1].Attempt != 2 {
		t.Fatalf("the retried mention's attempts = %#v, want its first and the Retry's", settled)
	}
	if settled[0].State != "failed" || settled[0].Error == nil ||
		!strings.Contains(*settled[0].Error, "superseded") {
		t.Fatalf("the attempt the Retry overtook = %#v, want it failed as superseded", settled[0])
	}
	if settled[1].State != "sent" {
		t.Fatalf("the Retry's attempt = %#v, want it sent", settled[1])
	}
	if !unclaimedSettled(t, database, retried, "session:s1", 1) {
		t.Fatal("the superseded attempt kept the claim its queued send held")
	}
	if sent := state.sent(); len(sent) != 2 || sent[0].body != "first" || sent[1].body != "retried" {
		t.Fatalf("sends = %#v, want the first comment's copy, stalled at the listener, and the Retry's one copy of the retried comment", sent)
	}
}

func unclaimedSettled(t *testing.T, database *store.Store, commentID, target string, attempt int) bool {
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
