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

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// senderTestSessions are the live sessions the mention sender's stand-in listener knows, each
// able to receive a steer, and s1 a BTW too, so a Retry of its mention in another mode resolves
// (TestARetryInAnotherModeThatTimedOutLeavesTheRecipientOneCopy).
const senderTestSessions = `[{"session_id":"s1","title":"planner","capabilities":["steer","btw"]},` +
	`{"session_id":"s2","title":"reviewer","capabilities":["steer"]},` +
	`{"session_id":"s3","title":"tester","capabilities":["steer"]}]`

// mentionListener is a stand-in Envoy listener for the mention sender's tests. It answers for
// senderTestSessions, resolves role:reviewer to s1, records every send in the order the sends
// arrive, holds a send to a held session until the test releases it, and holds a lookup of a held
// path the same way.
type mentionListener struct {
	mu          sync.Mutex
	sends       []mentionListenerSend
	held        map[string]chan struct{}
	heldLookups map[string]chan struct{}
	// refused holds the sessions whose sends the listener answers 503: a send the recipient's
	// host refuses, which fails its attempt.
	refused map[string]struct{}
	// stalls holds the next send to a session before the listener records it at all, so a send
	// the test has not released has not reached the recipient yet.
	stalls map[string]*mentionStall
	// answers holds the ANSWER to the next send to a session, which the listener records first:
	// that send reached the recipient and only its receipt is outstanding (holdAnswer).
	answers map[string]*mentionStall
	// dedupe makes the listener answer duplicate for a send repeating the key of one it already
	// took for that session, as the stream does inside contracts.DeliveryDuplicateWindow
	// (dropRepeats); delivered holds the keys it has taken.
	dedupe    bool
	delivered map[string]struct{}
	// landed, when set, is called with each send the listener hands its recipient - recorded,
	// neither refused nor answered as a repeat - while the listener's lock is held, so a test can
	// place it in one order with copies that reach the recipient some other way.
	landed  func(mentionListenerSend)
	arrived chan string
	// lookupsHeld counts the lookups the listener is holding (holdLookups), and lookupsAnswered the
	// lookups it has answered - every GET it wrote an answer to, a held one once released - both
	// under mu, for a test that reads how far a comment's lookups have come.
	lookupsHeld     int
	lookupsAnswered int
}

// mentionStall is one held-back send: reached is closed when that send arrives at the listener,
// and release when the test lets it be recorded and answered.
type mentionStall struct {
	reached chan struct{}
	release chan struct{}
}

// mentionListenerSend is one send the listener took: the session it was for, its body, the
// idempotency key it went under, and whether the listener answered it as a repeat of a key it
// already held for that session, which means the recipient was not handed it again (dropRepeats).
type mentionListenerSend struct {
	session, body, key string
	duplicate          bool
}

// is reports whether the send carried body to session.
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
			// Counted once the switch below has written the lookup's answer.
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
			// The listener's own refusal for a role no session claims (writeRoleHolderError).
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"no holder for role unheld","reason":"unclaimed"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/roles/lapsed":
			// The listener's own refusal for a role whose holder the registry calls gone
			// (writeRoleHolderError, reason holder_lapsed).
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"holder ses_gone of role lapsed is gone","reason":"holder_lapsed","holder":"ses_gone","holder_state":"gone"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/roles/unreadable":
			// The listener's 500 for a claim record it cannot decode (writeRoleClaimUnreadable).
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
			// A refused send is handed to nobody, so it leaves the recipient's host no key.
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
	t.Cleanup(listener.Close)
	return listener, state
}

// hold makes every send to sessions wait until the returned release is called; release may be
// called more than once.
func (l *mentionListener) hold(sessions ...string) func() {
	gate := make(chan struct{})
	l.mu.Lock()
	for _, session := range sessions {
		l.held[session] = gate
	}
	l.mu.Unlock()
	return sync.OnceFunc(func() { close(gate) })
}

// holdAnswer holds the ANSWER to the next send to session: the listener records that send, so the
// frame reached the recipient, and only its receipt waits. landed is closed when it is recorded;
// release lets the listener answer it, and may be called more than once. Every other send is
// answered as usual, so a lane behind it is not held with it.
func (l *mentionListener) holdAnswer(session string) (landed <-chan struct{}, release func()) {
	answer := &mentionStall{reached: make(chan struct{}), release: make(chan struct{})}
	l.mu.Lock()
	l.answers[session] = answer
	l.mu.Unlock()
	return answer.reached, sync.OnceFunc(func() { close(answer.release) })
}

// dropRepeats makes the listener answer duplicate for a send that repeats the key of one it has
// already taken for that session, as the stream and the hosts do inside
// contracts.DeliveryDuplicateWindow: that frame is not handed to the recipient a second time, and
// the attempt behind it records a duplicate.
func (l *mentionListener) dropRepeats() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.dedupe = true
}

// stall holds the next send to session before the listener records it - a send that has not
// reached the recipient at all - and lets every later send through. reached is closed when that
// send arrives; release lets it be recorded and answered, and may be called more than once.
func (l *mentionListener) stall(session string) (reached <-chan struct{}, release func()) {
	stall := &mentionStall{reached: make(chan struct{}), release: make(chan struct{})}
	l.mu.Lock()
	l.stalls[session] = stall
	l.mu.Unlock()
	return stall.reached, sync.OnceFunc(func() { close(stall.release) })
}

// holdLookups makes every GET of path wait until the returned release is called; release may be
// called more than once.
func (l *mentionListener) holdLookups(path string) func() {
	gate := make(chan struct{})
	l.mu.Lock()
	l.heldLookups[path] = gate
	l.mu.Unlock()
	return sync.OnceFunc(func() { close(gate) })
}

// listenerLookupPath is the path the mention stand-in answers a lookup of target on: a role's
// holder for role:<name>, else the session's registry record.
func listenerLookupPath(target string) string {
	if role, isRole := strings.CutPrefix(target, "role:"); isRole {
		return "/v1/roles/" + role
	}
	return "/v1/registry/" + strings.TrimPrefix(target, "session:")
}

// pastAnyRun is a listener client window no test run reaches: a server built with it leaves the
// end of each such call to the listener's answer, never to the machine's speed.
const pastAnyRun = 24 * time.Hour

// postMentionedCommentInBackground posts the comment as postMentionedComment does, on a goroutine
// of its own, and answers the channel its response arrives on, for a test that waits for that
// response with testwait.Receive. The request is built here, on the test's goroutine, so the one
// that serves it calls nothing that can fail the test.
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

// awaitSend waits for the next send to arrive and returns the session it is for. Its one bound is
// the test binary's deadline (testwait.Receive).
func (l *mentionListener) awaitSend(t *testing.T) string {
	t.Helper()
	return testwait.Receive(t, "a mention send to reach the listener", l.arrived)
}

func (l *mentionListener) sent() []mentionListenerSend {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.sends)
}

// bodiesTo is the body of every send the listener took for session, in the order it took them.
func (l *mentionListener) bodiesTo(session string) []string {
	bodies := []string{}
	for _, send := range l.sent() {
		if send.session == session {
			bodies = append(bodies, send.body)
		}
	}
	return bodies
}

// unclaimedPending reports whether the comment's attempt for target is pending with no sender's
// claim on it: the shape of an attempt whose send the mention sender refused, and of one whose
// claim lapsed.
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

// claimedPending reports whether the comment's attempt for target is pending under a live claim:
// committed and claimed, which is how the mention sender holds a send waiting on its lane, and how
// a sender holds the attempt its send is in flight for.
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

// allSent reports whether every attempt settled sent.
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
func TestMentionSendsRunAfterTheCommentHasAnswered(t *testing.T) {
	t.Parallel()
	clock := clocktest.Held()
	listener, state := newMentionListenerOn(t, clock.Now)
	handler, database, _ := newTestServer(t, testServerOptions{envoyURL: listener.URL, clock: clock})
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
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL, clock: clock})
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
		envoyURL: listener.URL, clock: clock, noRelay: true,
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

// lapsedStore is a store on a database of the row's own (storetest.Open) whose every connection
// judges a delivery claim on lapse, the lease it answers, rather than on model.DeliveryClaimLapse:
// its pool (storetest.Reopened, closed after the row ends) opens each connection with
// dispatch.delivery_claim_lapse as a startup parameter, which model.DeliveryClaimLapseInterval
// reads. The separate pools store.Pool opens - the listener, lease and outbox pools among them -
// copy that pool's configuration, so their connections carry it too. The row hands the store to its
// server (testServerOptions.store), so the server, its delivery sweep and the row's own reads all
// judge claims on the window the row sets. The lease is read back on the pool, as the setting and
// through the predicates' own interval, before anything runs on the store.
//
// lapse is claimLapseSpans claimRunSpans, whole seconds as the span is, so no claim written in the
// row lapses before the row ends. It is the window the row's claims are judged in: a claim the
// product wrote in the past is live through it, one moved back past it has lapsed, and a defect
// that judged a claim lapsed as soon as it was written shows in the row.
//
// The setting is a startup parameter of a pool of the row's own rather than `alter database ...
// set` on the clone: the pod's test role may not write a placeholder setting on a database, even
// one it owns (`ERROR:  permission denied to set parameter "dispatch.delivery_claim_lapse"`). Nor
// is it a session SET on a pooled connection, which a connection the pool opens later would not
// carry.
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

// claimLapseSpans is how many claimRunSpans a row's claim lease (lapsedStore) is.
const claimLapseSpans = 4

// claimRunSpan is the span a row's claim lease is a multiple of: the time left until every wait of
// the row gives up (testwait.GiveUpAt), or pastAnyRun under -timeout 0, which sets no such moment,
// rounded up to whole seconds. Nothing in the row is judged past that moment, so a claim that is
// still live a span after the row began is live whenever the row judges it. The span is at most an
// eighth of model.MentionSweepWindow (9 h, which no run takes), so every lease a row writes stays
// inside the delivery sweep's window under any -timeout, and the sweep takes only an attempt
// created within model.MentionSweepWindow (OwedMentionAttemptSQL); pastAnyRun (24 h) would age an
// attempt 96 h back, out of the 72 h window, and the sweep would take nothing.
func claimRunSpan(t *testing.T) time.Duration {
	t.Helper()
	left := pastAnyRun
	if end, bounded := testwait.GiveUpAt(t); bounded {
		left = time.Until(end)
	}
	return min((left+time.Second-1)/time.Second*time.Second, model.MentionSweepWindow/8)
}

// runOutboxBeside runs the outbox beside the test, as a Dispatch process runs it beside its API,
// publishing through publisher every event it decides on, until the test ends.
func runOutboxBeside(t *testing.T, deps Deps, publisher outbox.Publisher) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		outbox.New(outbox.Deps{
			Store: deps.Store, Publisher: publisher, Broker: deps.Events,
			Listen: deps.Store.Pool.Listener, Intents: relayOf(deps),
		}).Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the outbox beside the test to return once cancelled", stopped)
	})
}

// joinRegisteredMentions stops the mention sender served runs and waits for its lanes and its
// claim refresh to return, so a test can put a sender of its own in its place. A test calls it
// before its first comment, while that sender holds nothing; its one bound is the test binary's
// deadline (testwait.Returns).
func joinRegisteredMentions(t *testing.T, served *server) {
	t.Helper()
	testwait.Returns(t, "the mention sender register built to stop, its lanes and its claim refresh returned, before it is replaced",
		served.mentions.wait)
}

// ageAttempts moves the creation of the comments' attempts a claim lease and a second into the
// past - the lease the database judges claims on, the row's own on a lapsedStore: a pass that
// takes an attempt only once it has waited that long takes these (the relay's adoption of an
// attempt an older build left, the delivery sweep's settle passes).
func ageAttempts(t *testing.T, database *store.Store, commentIDs ...string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update comment_deliveries set created_at = created_at - `+model.DeliveryClaimLapseInterval+` - interval '1 second'
		where comment_id = any($1)
	`, commentIDs); err != nil {
		t.Fatalf("age the attempts: %v", err)
	}
}

// rereadNone is the reread of a fake mention sender whose refresh never fails, so the sender never
// asks it: it answers no row's claim as the sender's.
func rereadNone(context.Context, []mentionClaim) ([]mentionClaim, error) { return nil, nil }

// fakeMentionClock is a fake for a mention sender's own clocks - its parks (mentionSender.clock)
// or its claim refreshes: its timers fire, and what it stamps ages, only as the test moves it.
func fakeMentionClock() *clocktest.Fake {
	return clocktest.New(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC))
}

// newMentionSenderOnHeld is a mention sender with the test's stand-ins for its four statements,
// whose claim refreshes tick every mentionClaimRefresh on a held fake no test moves
// (newMentionSenderOn, clocktest.Held): none runs but the ones a test makes itself
// (refreshHeldClaims), and none arms a timer on a fake the test moves the sender's parks on.
func newMentionSenderOnHeld(
	lifetime context.Context,
	send func(context.Context, mentionSend) (mentionSend, bool),
	refresh func(context.Context, []mentionClaim) ([]mentionClaim, error),
	reread func(context.Context, []mentionClaim) ([]mentionClaim, error),
	release func(context.Context, []mentionClaim) error,
) *mentionSender {
	return newMentionSenderOn(lifetime, mentionClaimRefresh, clocktest.Held(), send, refresh, reread, release)
}

// stopMentionSender ends sender's lifetime with stop and waits, through the shared wait, for its
// lanes - each logging its late WARNs as its sends leave - and its claim refresh to return
// (mentionSender.wait): a send the test holds in flight would hold that wait. A second call stops
// nothing more and returns at once.
func stopMentionSender(t testing.TB, stop context.CancelFunc, sender *mentionSender) {
	t.Helper()
	stop()
	testwait.Returns(t, "the mention sender's lanes and its claim refresh to return once its lifetime ended", sender.wait)
}

// queuedAndInFlight is how many sends sender holds on its lanes, not started yet, and how many it
// holds in flight.
func queuedAndInFlight(sender *mentionSender) (queued, inflight int) {
	sender.mu.Lock()
	defer sender.mu.Unlock()
	for _, sends := range sender.lanes {
		queued += len(sends)
	}
	return queued, len(sender.held) - queued
}

// postMentionOfS1 posts a comment on the issue mentioning s1 and answers its id.
func postMentionOfS1(t *testing.T, handler http.Handler, issueKey, body string) string {
	t.Helper()
	return decodeMentionedComment(t, postMentionedComment(t, handler, issueKey, map[string]any{
		"body": body, "mentions": []map[string]any{{"target": "session:s1"}},
	})).ID
}

// asAnOlderBuildsAttempts makes every pending attempt of the comment one a build before the
// delivery intents left: it drops the delivery intents the write committed, gives the claim each
// attempt committed under back, and moves the attempts' creation back by age (zero leaves it).
// It answers those attempts, as the sweep of that build would read them. A write of this build
// commits each attempt claimed and with its intent, and sends nothing itself
// (dispatch://INFRA-7343), so a test of what that older build left seeds it this way.
func asAnOlderBuildsAttempts(t *testing.T, database *store.Store, commentID string, age time.Duration) []owedDelivery {
	t.Helper()
	return anOlderBuildsAttempts(t, database, commentID, 0, age)
}

// asAnOlderBuildsAttempt is asAnOlderBuildsAttempts for one attempt number of the comment: the
// attempt a Retry opened, where the attempts beside it wait on a lane and must stay as that lane
// left them. Only that attempt's intent is dropped.
func asAnOlderBuildsAttempt(
	t *testing.T, database *store.Store, commentID string, attempt int, age time.Duration,
) []owedDelivery {
	t.Helper()
	return anOlderBuildsAttempts(t, database, commentID, attempt, age)
}

// anOlderBuildsAttempts is the seed both make: attempt 0 is every pending attempt of the comment.
func anOlderBuildsAttempts(
	t *testing.T, database *store.Store, commentID string, attempt int, age time.Duration,
) []owedDelivery {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		delete from delivery_intents
		where post_kind = 'comment' and post_id = $1 and ($2 = 0 or attempt = $2)
	`, commentID, attempt); err != nil {
		t.Fatalf("drop the delivery intents of comment %s: %v", commentID, err)
	}
	rows, err := database.Pool.Query(ctx, `
		update comment_deliveries
		set claimed_at = null, created_at = created_at - make_interval(secs => $2)
		where comment_id = $1 and state = 'pending' and ($3 = 0 or attempt = $3)
		returning target, attempt, delivery
	`, commentID, age.Seconds(), attempt)
	if err != nil {
		t.Fatalf("take the claims of comment %s's attempts: %v", commentID, err)
	}
	owed, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (owedDelivery, error) {
		delivery := owedDelivery{commentID: commentID}
		return delivery, row.Scan(&delivery.target, &delivery.attempt, &delivery.delivery)
	})
	if err != nil {
		t.Fatalf("read comment %s's attempts: %v", commentID, err)
	}
	return owed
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
		envoyURL: listener.URL, envoyTimeout: pastTheRun,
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
	// The first comment's send left before the Retry was written - the relay sends each mention
	// behind its own write, where the base held it on a lane until the stall ended
	// (dispatch://INFRA-7343) - so the listener was handed it first and stalled on it, and the
	// Retry's copy of the retried comment came next. Each comment reached s1 once.
	if sent := state.sent(); len(sent) != 2 || sent[0].body != "first" || sent[1].body != "retried" {
		t.Fatalf("sends = %#v, want the first comment's copy, stalled at the listener, and the Retry's one copy of the retried comment", sent)
	}
}

// unclaimedSettled reports whether the comment's attempt for target is settled with its claim
// given back: the shape of an attempt a sender settled without sending it.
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

// A stop that outlasts the drain still gives back the claims of the sends the sender never
// started: that release runs on a context of its own, not the one the drain's timeout cancels,
// so the attempts are left pending and unclaimed for the next delivery sweep pass rather than
// held by a claim nothing writes again.
func TestTheMentionDrainGivesBackItsClaimsAfterItsSendContextIsCancelled(t *testing.T) {
	t.Parallel()
	lifetime, stop := context.WithCancel(context.Background())
	defer stop()
	started, finish := make(chan struct{}), make(chan struct{})
	var released []mentionClaim
	var releaseErr error
	// The sender's claim refresh runs on a fake no one moves, so none runs beside the drain.
	sender := newMentionSenderOnHeld(lifetime,
		func(context.Context, mentionSend) (mentionSend, bool) {
			close(started)
			<-finish
			return mentionSend{}, false
		},
		func(context.Context, []mentionClaim) ([]mentionClaim, error) { return nil, nil },
		rereadNone,
		func(ctx context.Context, held []mentionClaim) error {
			releaseErr = ctx.Err()
			released = append(released, held...)
			return ctx.Err()
		},
	)
	queued := mentionSend{
		comment: model.Comment{ID: "queued"}, mention: ResolvedMention{Target: "session:s1"},
		attempt: 1, claimed: time.Now(),
	}
	sender.enqueue(context.Background(), mentionSend{
		comment: model.Comment{ID: "in flight"}, mention: ResolvedMention{Target: "session:s1"},
		attempt: 1, claimed: time.Now(),
	})
	testwait.Receive(t, "the send in flight to reach the stand-in send", started)
	sender.enqueue(context.Background(), queued)

	// SIGTERM, then a stop that takes longer than the drain: the sends' context is cancelled
	// before the drain gets to the claims it still holds.
	stop()
	sender.cancel()
	close(finish)
	testwait.Returns(t, "the mention sender to drain once its send in flight finished: its lane and its claim refresh returned, "+
		"the claim of the send it never started given back", sender.wait)

	if releaseErr != nil {
		t.Fatalf("the drain released the claims on a context that was already %v, want a live one", releaseErr)
	}
	if len(released) != 1 || released[0].key != queued.key() {
		t.Fatalf("the drain gave back %#v, want the claim of the send it never started", released)
	}
}
