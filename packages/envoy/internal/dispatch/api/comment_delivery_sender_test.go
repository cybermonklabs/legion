package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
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

// refuseSends makes every send to session from now on answer the refusal its host gave, so the
func (l *mentionListener) refuseSends(session string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.refused[session] = struct{}{}
}

func (l *mentionListener) allowSends(session string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.refused, session)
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

func (l *mentionListener) lookupCounts() (held, answered int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lookupsHeld, l.lookupsAnswered
}

func awaitLookupsHeldAtTheirBound(t *testing.T, fake *clocktest.Fake, state *mentionListener, bound time.Time, held, answered int) {
	t.Helper()
	what := fmt.Sprintf("the listener to hold %d lookups and to have answered %d, no other lookup's bound pending at %s",
		held, answered, bound.Format(time.RFC3339Nano))
	testwait.Until(t, what, func() (string, bool) {
		holding, took := state.lookupCounts()
		armed := fake.Armed()
		atBound := 0
		for _, at := range armed {
			if at.Equal(bound) {
				atBound++
			}
		}
		reading := fmt.Sprintf("the listener holds %d lookups and has answered %d; %d deadlines pending at the bound, of %v",
			holding, took, atBound, armed)
		return reading, holding == held && took == answered && atBound == held
	})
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

func attemptClaimedAt(t *testing.T, database *store.Store, commentID, target string) time.Time {
	t.Helper()
	var claimed time.Time
	if err := database.Pool.QueryRow(context.Background(), `
		select claimed_at from comment_deliveries where comment_id = $1 and target = $2 and attempt = 1
	`, commentID, target).Scan(&claimed); err != nil {
		t.Fatalf("read the claim on the attempt of %s for %s: %v", commentID, target, err)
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
// one names it by role and the next by session: both resolve to the same session, and so to the
// same lane. While the first comment's send is held, the second's attempt waits on that lane
// under this process's claim, with its send not started: queued on s1's lane behind the first.
// The server's clock is held (clocktest.Held), so the first comment's lookup of the role counts as
// answered however late the listener's answer reaches it: a lookup its bound (mentionLookupTimeout)
// cut short would key that send by the role's string, on a lane of its own.
func TestMentionSendsReachOneRecipientInTheOrderItsCommentsWereAccepted(t *testing.T) {
	t.Parallel()
	clock := clocktest.Held()
	listener, state := newMentionListenerOn(t, clock.Now)
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL, clock: clock})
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
	s1 := laneKey{recipient: "session:s1"}
	lane, queued := queuedLane(served.mentions, second.ID)
	if !queued || lane != s1 {
		t.Fatalf("the second comment's send is queued %t, on lane %+v, want it queued on %+v behind the first", queued, lane, s1)
	}

	release()
	settledCommentDeliveries(t, database, first.ID)
	settledCommentDeliveries(t, database, second.ID)
	if sent := state.sent(); len(sent) != 2 || !sent[0].is("s1", "first") ||
		!sent[1].is("s1", "second") {
		t.Fatalf("sends = %#v, want first then second, both to s1", sent)
	}
}

func queuedLane(sender *mentionSender, commentID string) (laneKey, bool) {
	sender.mu.Lock()
	defer sender.mu.Unlock()
	for lane, sends := range sender.lanes {
		for _, send := range sends {
			if send.comment.ID == commentID {
				return lane, true
			}
		}
	}
	return laneKey{}, false
}

// A recipient whose send is held - a slow or unanswering session - does not hold back the
// sends to anyone else. The server's clock is held (clocktest.Held), so no window of the listener
// client's ends the held send before the test releases it.
func TestABlockedMentionRecipientDoesNotHoldBackAnother(t *testing.T) {
	t.Parallel()
	clock := clocktest.Held()
	listener, state := newMentionListenerOn(t, clock.Now)
	handler, database := newTargetedMessageHandlerOn(t, listener.URL, clock)
	release := state.hold("s1")
	defer release()
	issue := createInteractionIssue(t, handler, "TEST", "A slow recipient", "before")

	blocked := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "For the slow one.", "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	state.awaitSend(t)
	other := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "For the other one.", "mentions": []map[string]any{{"target": "session:s2"}},
	}))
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

// A comment's mention lookups all run at once, so its mentions cost the comment one listener
// round trip rather than one each. The listener holds each session's first lookup until all three
// have reached it, and the server's clock is held (clocktest.Held), so neither a lookup's bound
// (mentionLookupTimeout) nor the listener client's window ever ends one: a comment that looked its
// mentions up one after another would wait on its first lookup for good, and the comment answers
// only when the three lookups were in flight together, however loaded the machine.
func TestMentionLookupsOfOneCommentRunAtOnce(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	looked := map[string]bool{}
	together := make(chan struct{})
	clock := clocktest.Held()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
			session := strings.TrimPrefix(r.URL.Path, "/v1/registry/")
			mu.Lock()
			first := !looked[session]
			looked[session] = true
			if first && len(looked) == 3 {
				close(together)
			}
			mu.Unlock()
			if first {
				select {
				case <-together:
				case <-r.Context().Done():
					return
				case <-t.Context().Done():
					return
				}
			}
			writeSessionRecordAt(t, w, senderTestSessions, session, clock.Now())
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			_, _ = w.Write([]byte(`{"event_id":"mention-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	testcleanup.Add(t, listener.Close)
	handler, database, _ := newTestServer(t, testServerOptions{envoyURL: listener.URL, clock: clock})
	issue := createInteractionIssue(t, handler, "TEST", "Concurrent lookups", "before")

	answered := postMentionedCommentInBackground(t, handler, issue.Key, map[string]any{
		"body":     "Three lookups.",
		"mentions": []map[string]any{{"target": "session:s1"}, {"target": "session:s2"}, {"target": "session:s3"}},
	})
	created := decodeMentionedComment(t, testwait.Receive(t,
		"the comment to answer, which it does only once its three mention lookups have reached the listener together", answered))
	settledCommentDeliveries(t, database, created.ID)
	mu.Lock()
	defer mu.Unlock()
	if len(looked) != 3 {
		t.Fatalf("the listener was asked for %d sessions, want the comment's three mentions", len(looked))
	}
}

type unansweredLookupComment struct {
	payload      model.CommentEventPayload
	sends        []mentionListenerSend
	destinations []string
}

type unansweredLookup struct {
	route, mention, hungPath string
	replyToS1                bool
	pinned                   bool
}

func commentWithAnUnansweredLookup(t *testing.T, lookup unansweredLookup) unansweredLookupComment {
	t.Helper()
	clock := clocktest.New(time.Now())
	listener, state := newMentionListenerOn(t, clock.Now)
	letAnswer := state.holdLookups(lookup.hungPath)
	defer letAnswer()
	handler, database, _ := newTestServer(t, testServerOptions{envoyURL: listener.URL, clock: clock})
	issue := createInteractionIssue(t, handler, "TEST", "An unanswered lookup", "before")
	if lookup.route != "" {
		if patched := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{
			"route": lookup.route,
		}, "alice"); patched.Code != http.StatusOK {
			t.Fatalf("set the route: status=%d body=%s", patched.Code, patched.Body.String())
		}
	}
	input := map[string]any{"body": "Are you there?", "mentions": []map[string]any{{"target": lookup.mention}}}
	if lookup.replyToS1 {
		root := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
			"body": "Where should this go?", "actor": map[string]any{"kind": "session", "id": "s1"},
		})
		input["reply_to"] = decodeMentionedComment(t, root).ID
	}

	targets := []string{lookup.mention}
	if lookup.route != "" && lookup.route != lookup.mention {
		targets = append(targets, lookup.route)
	}
	held := 0
	for _, target := range targets {
		if listenerLookupPath(target) == lookup.hungPath {
			held++
		}
	}
	if held == 0 {
		t.Fatalf("none of the comment's lookups %v is of %s, the path the listener holds", targets, lookup.hungPath)
	}
	bound := clock.Now().Add(mentionLookupTimeout)
	_, lookupsAnswered := state.lookupCounts()
	lookupsAnswered += len(targets) - held
	answered := postMentionedCommentInBackground(t, handler, issue.Key, input)
	awaitLookupsHeldAtTheirBound(t, clock, state, bound, held, lookupsAnswered)
	clock.Set(bound)
	created := decodeMentionedComment(t, testwait.Receive(t,
		"the comment to answer once the bound of its lookup of "+lookup.hungPath+" ran out, the listener still holding it", answered))
	pinnedTo := func(sessionID *string) bool {
		if lookup.pinned {
			return sessionID != nil && *sessionID == "s1"
		}
		return sessionID == nil
	}
	if len(created.Mentions) != 1 || !pinnedTo(created.Mentions[0].SessionID) {
		t.Fatalf("mentions = %#v, want the one mention pinned to s1 only when its own lookup answered (%v)",
			created.Mentions, lookup.pinned)
	}
	if len(created.Deliveries) != 1 || created.Deliveries[0].State != "pending" ||
		!pinnedTo(created.Deliveries[0].SessionID) || created.Deliveries[0].Error != nil {
		t.Fatalf("deliveries = %#v, want one pending attempt with no failure, on s1 only when pinned (%v)",
			created.Deliveries, lookup.pinned)
	}

	events := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice")
	if events.Code != http.StatusOK {
		t.Fatalf("read events: status=%d body=%s", events.Code, events.Body.String())
	}
	var payload *model.CommentEventPayload
	for _, event := range decodeBody[[]struct {
		Type    string                    `json:"type"`
		Payload model.CommentEventPayload `json:"payload"`
	}](t, events) {
		if event.Type == "comment.created" && event.Payload.ID == created.ID {
			payload = &event.Payload
		}
	}
	if payload == nil {
		t.Fatalf("no comment.created event for %s: %s", created.ID, events.Body.String())
	}
	if len(payload.Mentions) != 1 || !pinnedTo(payload.Mentions[0].SessionID) {
		t.Fatalf("comment.created mentions = %#v, want the one mention pinned to s1 only when its own lookup answered (%v)",
			payload.Mentions, lookup.pinned)
	}

	letAnswer()
	settled := settledCommentDeliveries(t, database, created.ID)
	if len(settled) != 1 || settled[0].State != "sent" || settled[0].SessionID == nil || *settled[0].SessionID != "s1" {
		t.Fatalf("the mention once the listener answered = %#v, want it sent to s1", settled)
	}
	published := eventDeliveries(t, database, "comment.created", created.ID)
	if len(published) != 1 {
		t.Fatalf("comment.created deliveries = %#v, want the one event's", published)
	}
	return unansweredLookupComment{payload: *payload, sends: state.sent(), destinations: published[0].Destinations}
}

// A listener whose mention lookup never answers delays the comment by at most
// mentionLookupTimeout, and the mention sender delivers the mention after the response once the
// listener answers. When the issue's route is the very string the comment mentions, both name
// one session, so the event suppresses the route by that string and the session hears the
// comment once, from the mention.
func TestAnUnansweredMentionOfTheRouteItselfSuppressesTheRouteCopy(t *testing.T) {
	t.Parallel()
	got := commentWithAnUnansweredLookup(t, unansweredLookup{
		route: "session:s1", mention: "session:s1", hungPath: "/v1/registry/s1",
	})
	if !got.payload.SuppressRoute || got.payload.SuppressedRoute != "session:s1" ||
		got.payload.SuppressedRouteSessionID != nil {
		t.Fatalf("comment.created suppresses route %v (%q, session %v), want session:s1 suppressed by its string",
			got.payload.SuppressRoute, got.payload.SuppressedRoute, got.payload.SuppressedRouteSessionID)
	}
	if len(got.sends) != 1 || got.sends[0].session != "s1" {
		t.Fatalf("the listener took sends %#v, want the one mention's, to s1", got.sends)
	}
	if slices.Contains(got.destinations, contracts.LegacyAgentSubject("s1")) {
		t.Fatalf("the outbox published comment.created to %v, want s1's topic left out: the mention delivered it",
			got.destinations)
	}
}

// A route that names the mentioned session by a different string - here session:s1, while the
// comment mentions role:reviewer, which s1 holds - is not suppressed when the mention's lookup
// goes unanswered: no session is known to compare, so the payload names none. The mention's own
// sender pins s1 on the attempt row when it sends, and the outbox reads that row rather than the
// payload, so the route copy to s1 is left to the mention and s1 hears the comment once.
func TestAnUnansweredMentionOfAnotherStringForTheRouteIsLeftToThatMention(t *testing.T) {
	t.Parallel()
	got := commentWithAnUnansweredLookup(t, unansweredLookup{
		route: "session:s1", mention: "role:reviewer", hungPath: "/v1/roles/reviewer",
	})
	if got.payload.SuppressRoute || got.payload.SuppressedRoute != "" || got.payload.SuppressedRouteSessionID != nil {
		t.Fatalf("comment.created suppresses route %v (%q, session %v), want no route suppressed",
			got.payload.SuppressRoute, got.payload.SuppressedRoute, got.payload.SuppressedRouteSessionID)
	}
	if len(got.sends) != 1 || got.sends[0].session != "s1" {
		t.Fatalf("the listener took sends %#v, want the one mention's, to s1", got.sends)
	}
	if slices.Contains(got.destinations, contracts.LegacyAgentSubject("s1")) {
		t.Fatalf("the outbox published comment.created to %v, want s1's topic left out: the attempt row names s1 though the payload's mention names nobody, and the mention delivered the comment",
			got.destinations)
	}
}

// A reply that mentions session:s1, the session that wrote its thread's root, names s1 even when
// s1's lookup goes unanswered: the comment's mentions name s1, so the author route leaves s1 to
// the mention, and s1 hears the reply once, from it.
func TestAnUnansweredSessionMentionOfTheRootAuthorSuppressesTheAuthorCopy(t *testing.T) {
	t.Parallel()
	got := commentWithAnUnansweredLookup(t, unansweredLookup{
		mention: "session:s1", hungPath: "/v1/registry/s1", replyToS1: true,
	})
	if len(got.sends) != 1 || got.sends[0].session != "s1" {
		t.Fatalf("the listener took sends %#v, want the one mention's, to s1", got.sends)
	}
	if slices.Contains(got.destinations, contracts.LegacyAgentSubject("s1")) {
		t.Fatalf("the outbox published comment.created to %v, want s1's topic left out: the mention delivered it",
			got.destinations)
	}
}

// A reply that mentions role:reviewer, which the root author s1 holds, names no session in its
// payload when the role's lookup goes unanswered. The mention's sender pins s1 on the attempt
// row when it sends, which is what the author route reads, so s1 is left to the mention there
// too and hears the reply once.
func TestAnUnansweredRoleMentionHeldByTheRootAuthorIsLeftToThatMention(t *testing.T) {
	t.Parallel()
	got := commentWithAnUnansweredLookup(t, unansweredLookup{
		mention: "role:reviewer", hungPath: "/v1/roles/reviewer", replyToS1: true,
	})
	if len(got.sends) != 1 || got.sends[0].session != "s1" {
		t.Fatalf("the listener took sends %#v, want the one mention's, to s1", got.sends)
	}
	if slices.Contains(got.destinations, contracts.LegacyAgentSubject("s1")) {
		t.Fatalf("the outbox published comment.created to %v, want s1's topic left out: the attempt row names s1 though the payload's mention names nobody, and the mention delivered the reply",
			got.destinations)
	}
}

// A session:s1 route whose own lookup goes unanswered still names s1, so a mention that resolves
// to s1 under another string - role:reviewer, which s1 holds - suppresses the route copy for s1:
// s1 hears the comment once, from the mention.
func TestARouteWhoseOwnLookupGoesUnansweredIsSuppressedForTheSessionItNames(t *testing.T) {
	t.Parallel()
	got := commentWithAnUnansweredLookup(t, unansweredLookup{
		route: "session:s1", mention: "role:reviewer", hungPath: "/v1/registry/s1", pinned: true,
	})
	if !got.payload.SuppressRoute || got.payload.SuppressedRoute != "session:s1" ||
		got.payload.SuppressedRouteSessionID == nil || *got.payload.SuppressedRouteSessionID != "s1" {
		t.Fatalf("comment.created suppresses route %v (%q, session %v), want session:s1 suppressed for s1",
			got.payload.SuppressRoute, got.payload.SuppressedRoute, got.payload.SuppressedRouteSessionID)
	}
	if len(got.sends) != 1 || got.sends[0].session != "s1" {
		t.Fatalf("the listener took sends %#v, want the one mention's, to s1", got.sends)
	}
	if slices.Contains(got.destinations, contracts.LegacyAgentSubject("s1")) {
		t.Fatalf("the outbox published comment.created to %v, want s1's topic left out: the mention delivered it",
			got.destinations)
	}
}

// A listener that answers no lookup at all delays a mentioned comment by one lookup bound
// (mentionLookupTimeout), also on an issue whose route is not one of the comment's mentions: the
// route's own lookup runs beside the mentions' lookups, not after them, so the two bounds do not
// add up. A lookup takes its bound as it starts (commentLookupBound), on the server's clock, a
// fake that stands still until the row moves it: both bounds stand at one moment,
// mentionLookupTimeout past the fake's, and the row moves the fake there only once the listener
// holds both the mention's lookup and the route's (awaitLookupsHeldAtTheirBound). A comment that
// looked the route up only after the mention's lookup ended would never have both held at once,
// and so would never answer, however fast or slow the machine. The listener holds both lookups
// until after the response, so the comment answered with neither answered.
func TestAListenerThatAnswersNoLookupDelaysARoutedCommentByOneTimeoutAtMost(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(time.Now())
	listener, state := newMentionListenerOn(t, clock.Now)
	letMentionAnswer := state.holdLookups("/v1/registry/s1")
	defer letMentionAnswer()
	letRouteAnswer := state.holdLookups("/v1/registry/s2")
	defer letRouteAnswer()
	var mu sync.Mutex
	started := map[string]bool{}
	reads := 0
	handler, database, _ := newTestServer(t, testServerOptions{
		envoyURL: listener.URL, clock: clock,
		mentionLookupBound: func(target string) time.Duration {
			mu.Lock()
			defer mu.Unlock()
			started[target] = true
			reads++
			return mentionLookupTimeout
		},
	})
	issue := createInteractionIssue(t, handler, "TEST", "A silent listener", "before")
	if patched := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{
		"route": "session:s2",
	}, "alice"); patched.Code != http.StatusOK {
		t.Fatalf("set the route: status=%d body=%s", patched.Code, patched.Body.String())
	}

	bound := clock.Now().Add(mentionLookupTimeout)
	_, lookupsAnswered := state.lookupCounts()
	answered := postMentionedCommentInBackground(t, handler, issue.Key, map[string]any{
		"body": "Is anyone there?", "mentions": []map[string]any{{"target": "session:s1"}},
	})
	awaitLookupsHeldAtTheirBound(t, clock, state, bound, 2, lookupsAnswered)
	clock.Set(bound)
	created := decodeMentionedComment(t, testwait.Receive(t,
		"the comment to answer once the one bound its mention's and its route's held lookups share ran out", answered))
	mu.Lock()
	bounds, targets := reads, len(started)
	mu.Unlock()
	if bounds != 2 || targets != 2 {
		t.Fatalf("the comment's lookups read %d bounds for %d targets, want one each for the mention and the route", bounds, targets)
	}

	letMentionAnswer()
	letRouteAnswer()
	settledCommentDeliveries(t, database, created.ID)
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

func claimAgeLiveThroughTheRun(lapse time.Duration) time.Duration {
	return lapse / claimLapseSpans * claimAgeSpans
}

const claimLapseSpans, claimAgeSpans = 4, 3

func claimRunSpan(t *testing.T) time.Duration {
	t.Helper()
	left := pastAnyRun
	if end, bounded := testwait.GiveUpAt(t); bounded {
		left = time.Until(end)
	}
	return min((left+time.Second-1)/time.Second*time.Second, model.MentionSweepWindow/8)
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

// A process that stops with mention sends still queued leaves their attempts pending with no
// claim. The next process's delivery sweep sends such an attempt once it has waited a claim
// lease, and leaves alone one whose claim is live, which another process's sender holds. That
// claim is the database's now() when the row writes it, so it is in the past when the sweep judges
// it, on a claim lease that outlasts the row (lapsedStore): the sweep reads it live however long
// the row takes, and a sweep that read a claim lapsed as soon as it was written would send it.
func TestTheSweepSendsAMentionAStoppedProcessLeftAndLeavesALiveClaimAlone(t *testing.T) {
	t.Parallel()
	listener, state := newMentionListener(t)
	stopping, stop := context.WithCancel(t.Context())
	lapsed, _ := lapsedStore(t)
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{
		store: lapsed, envoyURL: listener.URL, lifetime: stopping,
	})
	issue := createInteractionIssue(t, handler, "TEST", "Recovered mentions", "before")

	stop()
	stranded := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Accepted while stopping.", "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	held := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Held by another sender.", "mentions": []map[string]any{{"target": "session:s2"}},
	}))
	if !unclaimedPending(t, database, stranded.ID, "session:s1") || !unclaimedPending(t, database, held.ID, "session:s2") {
		t.Fatal("a comment accepted while the process stopped had its attempt taken")
	}
	if _, err := database.Pool.Exec(context.Background(), `
		update comment_deliveries set claimed_at = now() where comment_id = $1
	`, held.ID); err != nil {
		t.Fatalf("claim the held attempt as another live sender: %v", err)
	}
	ageAttempts(t, database, stranded.ID, held.ID)
	next, stopNext := context.WithCancel(t.Context())
	restarted := register(http.NewServeMux(), next, deps)
	if err := restarted.resumeOwedDeliveries(context.Background()); err != nil {
		t.Fatalf("resume the owed deliveries: %v", err)
	}
	settled := waitForCommentDeliveries(t, database, stranded.ID, "the owed attempt sent", allSent)
	stopNext()
	testwait.Returns(t, "the restarted process's background work (its sweep's send, its mention sender) to end once its lifetime ended",
		restarted.waitBackground)

	if settled[0].SessionID == nil || *settled[0].SessionID != "s1" {
		t.Fatalf("the recovered attempt = %#v, want it sent to s1", settled)
	}
	if attempts := waitForCommentDeliveries(t, database, held.ID, "the held attempt", func([]model.CommentDelivery) bool {
		return true
	}); len(attempts) != 1 || attempts[0].State != "pending" {
		t.Fatalf("the attempt another sender holds = %#v, want it left pending", attempts)
	}
	if sent := state.sent(); len(sent) != 1 || sent[0].session != "s1" {
		t.Fatalf("sends = %#v, want the owed attempt's one send to s1", sent)
	}
}

// A rolling update starts the successor before the old process is stopped. SIGTERM ends the old
// process's lifetime before its HTTP drain, so a comment that commits during that drain is
// refused by the old process's sender and its attempt stays pending with no claim. The
// successor's delivery sweep sends it, once.
func TestARollingUpdatesSuccessorSendsTheMentionTheOldProcessAcceptedWhileDraining(t *testing.T) {
	t.Parallel()
	listener, state := newMentionListener(t)
	stopping, stop := context.WithCancel(t.Context())
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL, lifetime: stopping})
	issue := createInteractionIssue(t, handler, "TEST", "A rolling update", "before")

	successorLifetime, stopSuccessor := context.WithCancel(t.Context())
	successor := register(http.NewServeMux(), successorLifetime, deps)
	defer func() {
		stopSuccessor()
		testwait.Returns(t, "the successor's background work (its sweep's send, its mention sender) to end once its lifetime ended",
			successor.waitBackground)
	}()

	stop()
	drained := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Accepted during the HTTP drain.", "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	if !unclaimedPending(t, database, drained.ID, "session:s1") {
		t.Fatal("a comment the old process accepted after its lifetime ended had its attempt taken before the successor's sweep")
	}
	ageAttempts(t, database, drained.ID)

	if err := successor.resumeOwedDeliveries(context.Background()); err != nil {
		t.Fatalf("resume the owed deliveries: %v", err)
	}
	settled := waitForCommentDeliveries(t, database, drained.ID, "the attempt sent by the successor", allSent)
	if settled[0].SessionID == nil || *settled[0].SessionID != "s1" {
		t.Fatalf("the successor's send = %#v, want it sent to s1", settled)
	}
	if sent := state.sent(); len(sent) != 1 || !sent[0].is("s1", "Accepted during the HTTP drain.") {
		t.Fatalf("sends = %#v, want the drained comment's one send to s1", sent)
	}
}

// A busy sender holds the claim of every send waiting on its lanes, so a sweep pass running
// meanwhile leaves each of them to it and each reaches its recipient once, in the order its
// comment was accepted. Every attempt of the lane, the send in flight's among them, is aged a claim
// lease, so only their claims keep them from the sweep: the sweep's read of what is owed leaves
// them out, and its pass takes none. Those claims are the ones the product wrote - the send in
// flight's try's, and the queued sends' as their comments committed - and its refresh loop runs on
// a fake no one moves (withMentionClaimRefreshOn), so nothing writes them again: each is in the past
// when the sweep judges it, on a claim lease that outlasts the row (lapsedStore), so it is live
// however long the row takes, and a sweep that read a claim lapsed as soon as it was written would
// take it. The server's clock is held (clocktest.Held), so no window of the listener client's ends
// the held send before the row releases it; a sweep pass that took one of the lane's sends would
// wait on the held listener, which the shared wait ends by name.
func TestTheSweepLeavesABusySendersUnstartedSendsToIt(t *testing.T) {
	t.Parallel()
	clock := clocktest.Held()
	listener, state := newMentionListenerOn(t, clock.Now)
	lapsed, _ := lapsedStore(t)
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
		store: lapsed, envoyURL: listener.URL, clock: clock,
	})
	withMentionClaimRefreshOn(t, served, clocktest.Held())
	issue := createInteractionIssue(t, handler, "TEST", "A busy sender", "before")
	release := state.hold("s1")
	defer release()
	post := func(body string) string {
		return decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
			"body": body, "mentions": []map[string]any{{"target": "session:s1"}},
		})).ID
	}

	sending := post("in flight")
	state.awaitSend(t)
	queued := []string{post("queued first"), post("queued second")}
	for _, comment := range queued {
		if !claimedPending(t, database, comment, "session:s1") {
			t.Fatalf("the attempt of %s behind the held send is not held by the sender", comment)
		}
	}
	comments := append([]string{sending}, queued...)
	ageAttempts(t, database, comments...)
	owed, err := served.owedDeliveries(context.Background())
	if err != nil {
		t.Fatalf("read the owed deliveries: %v", err)
	}
	for _, delivery := range owed {
		if slices.Contains(comments, delivery.commentID) {
			t.Fatalf("the delivery sweep reads the attempt of %s owed while the busy sender holds it under a live claim (row %v)",
				delivery.commentID, attemptClaimedAt(t, database, delivery.commentID, "session:s1"))
		}
	}
	var resumed error
	testwait.Returns(t, "the sweep pass to return while the lane's first send is held: it takes none of the busy sender's sends, so it waits on none of them",
		func() { resumed = served.resumeOwedDeliveries(context.Background()) })
	if resumed != nil {
		t.Fatalf("resume the owed deliveries: %v", resumed)
	}

	release()
	for _, comment := range comments {
		if settled := settledCommentDeliveries(t, database, comment); !allSent(settled) {
			t.Fatalf("comment %s attempts = %#v, want it sent", comment, settled)
		}
	}
	if sent := state.sent(); len(sent) != 3 || sent[0].body != "in flight" || sent[1].body != "queued first" ||
		sent[2].body != "queued second" {
		t.Fatalf("listener sends = %#v, want each comment sent once, in order", sent)
	}
}

// A mention past the sender's queue bound is not queued: the claim its attempt committed with is
// given back, so the attempt is pending and unclaimed, and the delivery sweep, once the queue has
// room and the attempt has waited a claim lease, sends it, once. The bound counts the send in
// flight as well as the queued one (mentionSender.held), so a capacity of two holds both. The
// server's clock is held (clocktest.Held), so no window of the listener client's ends the held
// send before the row releases it.
func TestAMentionPastTheQueueBoundIsSentOnceTheQueueDrains(t *testing.T) {
	t.Parallel()
	clock := clocktest.Held()
	listener, state := newMentionListenerOn(t, clock.Now)
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL, clock: clock})
	served.mentions.mu.Lock()
	served.mentions.capacity = 2
	served.mentions.mu.Unlock()
	release := state.hold("s1")
	defer release()
	issue := createInteractionIssue(t, handler, "TEST", "A full queue", "before")
	post := func(body string) string {
		return decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
			"body": body, "mentions": []map[string]any{{"target": "session:s1"}},
		})).ID
	}

	sending := post("in flight")
	state.awaitSend(t)
	queued := post("queued")
	refused := post("past the bound")
	if !claimedPending(t, database, queued, "session:s1") {
		t.Fatal("the attempt behind the held send is not held by the sender")
	}
	if !unclaimedPending(t, database, refused, "session:s1") {
		t.Fatal("the attempt past the queue's bound kept the claim it committed with")
	}

	release()
	for _, comment := range []string{sending, queued} {
		if settled := settledCommentDeliveries(t, database, comment); !allSent(settled) {
			t.Fatalf("comment %s attempts = %#v, want it sent", comment, settled)
		}
	}
	if !unclaimedPending(t, database, refused, "session:s1") {
		t.Fatal("the attempt past the bound was taken before it waited a claim lease")
	}
	ageAttempts(t, database, refused)
	if err := served.resumeOwedDeliveries(context.Background()); err != nil {
		t.Fatalf("resume the owed deliveries: %v", err)
	}
	if settled := settledCommentDeliveries(t, database, refused); !allSent(settled) {
		t.Fatalf("comment %s attempts = %#v, want it sent by the delivery sweep", refused, settled)
	}
	if sent := state.sent(); len(sent) != 3 || sent[0].body != "in flight" || sent[1].body != "queued" ||
		sent[2].body != "past the bound" {
		t.Fatalf("sends = %#v, want each comment sent once, in order", sent)
	}
}

// The queue's bound holds at a capacity of one: the send in flight takes the one place
// (mentionSender.held), so a second mention, accepted while the first is in flight, is not
// queued. The claim its attempt committed with is given back, so the attempt is pending and
// unclaimed, and the delivery sweep sends it once it has waited a claim lease: once, after the
// first. The server's clock is held (clocktest.Held), so no window of the listener client's ends
// the held send before the row releases it.
func TestAQueueOfOneRefusesASecondSendWhileTheFirstIsInFlight(t *testing.T) {
	t.Parallel()
	clock := clocktest.Held()
	listener, state := newMentionListenerOn(t, clock.Now)
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL, clock: clock})
	served.mentions.mu.Lock()
	served.mentions.capacity = 1
	served.mentions.mu.Unlock()
	release := state.hold("s1")
	defer release()
	issue := createInteractionIssue(t, handler, "TEST", "A queue of one", "before")
	post := func(body string) string {
		return decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
			"body": body, "mentions": []map[string]any{{"target": "session:s1"}},
		})).ID
	}

	sending := post("in flight")
	state.awaitSend(t)
	refused := post("past the bound")
	queued, inflight := queuedAndInFlight(served.mentions)
	t.Logf("with the first send in flight: queued %d, in flight %d, of a capacity of 1", queued, inflight)
	if !unclaimedPending(t, database, refused, "session:s1") {
		t.Fatal("the second attempt, accepted while the first send was in flight, kept the claim it committed with: the queue took it past its capacity of 1")
	}
	if queued+inflight > 1 {
		t.Fatalf("the queue holds %d sends and %d in flight, past its capacity of 1", queued, inflight)
	}

	release()
	if settled := settledCommentDeliveries(t, database, sending); !allSent(settled) {
		t.Fatalf("comment %s attempts = %#v, want it sent", sending, settled)
	}
	if !unclaimedPending(t, database, refused, "session:s1") {
		t.Fatal("the attempt past the bound was taken before it waited a claim lease")
	}
	ageAttempts(t, database, refused)
	if err := served.resumeOwedDeliveries(context.Background()); err != nil {
		t.Fatalf("resume the owed deliveries: %v", err)
	}
	if settled := settledCommentDeliveries(t, database, refused); !allSent(settled) {
		t.Fatalf("comment %s attempts = %#v, want it sent by the delivery sweep", refused, settled)
	}
	if sent := state.sent(); len(sent) != 2 || sent[0].body != "in flight" || sent[1].body != "past the bound" {
		t.Fatalf("sends = %#v, want each comment sent once, in order", sent)
	}
}

func runOutboxBeside(t *testing.T, deps Deps, publisher outbox.Publisher) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		outbox.New(outbox.Deps{
			Store: deps.Store, Publisher: publisher, Broker: events.NewBroker(),
			Listen: deps.Store.Pool.Listener, Logger: deps.Logger,
		}).Run(ctx)
	}()
	testcleanup.Add(t, func() {
		cancel()
		testwait.Receive(t, "the outbox beside the test to return once cancelled", stopped)
	})
}

func withMentionClaimRefresh(t *testing.T, served *server, period time.Duration) {
	t.Helper()
	joinRegisteredMentions(t, served)
	served.mentions = newMentionSender(served.lifetime, served.deps.Logger, period, served.sendCommentMention,
		served.refreshMentionClaims, served.rereadMentionClaims, served.releaseMentionClaims)
}

func withMentionClaimRefreshOn(t *testing.T, served *server, refreshes *clocktest.Fake) {
	t.Helper()
	joinRegisteredMentions(t, served)
	served.mentions = newMentionSenderOn(served.lifetime, served.deps.Logger, mentionClaimRefresh, refreshes, served.sendCommentMention,
		served.refreshMentionClaims, served.rereadMentionClaims, served.releaseMentionClaims)
}

func joinRegisteredMentions(t *testing.T, served *server) {
	t.Helper()
	testwait.Returns(t, "the mention sender register built to stop, its lanes and its claim refresh returned, before it is replaced",
		served.mentions.wait)
}

func rereadNone(context.Context, []mentionClaim) ([]mentionClaim, error) { return nil, nil }

func fakeMentionClock() *clocktest.Fake {
	return clocktest.New(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC))
}

func newMentionSenderOnHeld(
	lifetime context.Context,
	logs *slog.Logger,
	send func(context.Context, mentionSend) (mentionSend, bool),
	refresh func(context.Context, []mentionClaim) ([]mentionClaim, error),
	reread func(context.Context, []mentionClaim) ([]mentionClaim, error),
	release func(context.Context, []mentionClaim) error,
) *mentionSender {
	return newMentionSenderOn(lifetime, logs, mentionClaimRefresh, clocktest.Held(), send, refresh, reread, release)
}

func stopMentionSender(t testing.TB, stop context.CancelFunc, sender *mentionSender) {
	t.Helper()
	stop()
	testwait.Returns(t, "the mention sender's lanes and its claim refresh to return once its lifetime ended", sender.wait)
}

func queuedAndInFlight(sender *mentionSender) (queued, inflight int) {
	sender.mu.Lock()
	defer sender.mu.Unlock()
	for _, sends := range sender.lanes {
		queued += len(sends)
	}
	return queued, len(sender.held) - queued
}

func ageQueuedClaims(t *testing.T, database *store.Store, sender *mentionSender, by time.Duration) {
	t.Helper()
	sender.mu.Lock()
	defer sender.mu.Unlock()
	var queued []mentionKey
	for _, sends := range sender.lanes {
		for _, send := range sends {
			queued = append(queued, send.key())
		}
	}
	if len(queued) == 0 {
		t.Fatal("the mention sender holds no queued send whose claim could age")
	}
	for _, key := range queued {
		var aged time.Time
		if err := database.Pool.QueryRow(context.Background(), `
			update comment_deliveries set claimed_at = claimed_at - make_interval(secs => $4)
			where comment_id = $1 and target = $2 and attempt = $3 and state = 'pending' and claimed_at is not null
			returning claimed_at
		`, key.comment, key.target, key.attempt, by.Seconds()).Scan(&aged); err != nil {
			t.Fatalf("age the claim on the queued attempt of %s for %s: %v", key.comment, key.target, err)
		}
		state := sender.held[key]
		state.claimed = aged
		sender.held[key] = state
	}
}

func awaitRefreshedClaims(t *testing.T, database *store.Store, commentIDs []string, target string, since time.Time) {
	t.Helper()
	what := fmt.Sprintf("the sender's refresh loop to write the claims of the %d queued attempts again, at or after %s on the database's clock",
		len(commentIDs), since.Format(time.RFC3339Nano))
	testwait.Until(t, what, func() (string, bool) {
		refreshed := refreshedClaims(t, database, commentIDs, target, since)
		return fmt.Sprintf("%d of the %d attempts under a claim written again", refreshed, len(commentIDs)),
			refreshed == len(commentIDs)
	})
}

func refreshedClaims(t *testing.T, database *store.Store, commentIDs []string, target string, since time.Time) int {
	t.Helper()
	var refreshed int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from comment_deliveries
		where comment_id = any($1::uuid[]) and target = $2 and attempt = 1 and state = 'pending'
		  and claimed_at >= $3
	`, commentIDs, target, since).Scan(&refreshed); err != nil {
		t.Fatalf("read the claims on the queued attempts: %v", err)
	}
	return refreshed
}

func postMentionOfS1(t *testing.T, handler http.Handler, issueKey, body string) string {
	t.Helper()
	return decodeMentionedComment(t, postMentionedComment(t, handler, issueKey, map[string]any{
		"body": body, "mentions": []map[string]any{{"target": "session:s1"}},
	})).ID
}

// A recipient's comments reach it in the order they were accepted however long its first send is
// held. The comments behind that send wait on the recipient's lane under the claim their attempts
// committed with, and the sender's refresh loop (keepClaims) writes each of those claims again, so
// a lane held longer than a claim lease keeps them: a delivery sweep pass that runs while every
// queued attempt is old enough to be owed takes none of them and sends nothing past the send in
// flight. The refresh loop runs every mentionClaimRefresh on a fake the row holds
// (withMentionClaimRefreshOn), which the row moves to the refresh the loop armed: no claim is
// written again before that move, and each is after it, by a statement the row reads as written at
// or after a moment of the database's clock read before the move (awaitRefreshedClaims).
//
// Every claim the refresh and the sweep judge is one the product wrote: the queued sends' as their
// comments committed, the ones the refresh writes again, and the send in flight's, which its try
// took. Before the refresh the row moves the queued sends' claims back on the database's clock
// (ageQueuedClaims), by three of the four spans of the row's time left that its own lease is
// (lapsedStore, claimAgeLiveThroughTheRun): each is then a span short of the lease, so the refresh
// finds it live however long the row takes, and a refresh that judged claims on half the lease or a
// quarter of it reads them lapsed, writes none, and fails the row. Every claim the sweep judges is
// in the past when it judges it, on that same lease, so a sweep that judged a claim lapsed as soon
// as it was written fails the row too. That a lapsed claim is not written again is
// TestALostRefreshNeverRevivesALapsedClaim's, and that a sweep takes the queued sends of a lane
// whose claims lapsed is the row below's. The server's clock is held (clocktest.Held), so no window
// of the listener client's ends the stalled send before the row releases it.
func TestAHeldLaneKeepsItsQueuedCommentsInOrderThroughASweep(t *testing.T) {
	t.Parallel()
	clock := clocktest.Held()
	listener, state := newMentionListenerOn(t, clock.Now)
	lapsed, lapse := lapsedStore(t)
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
		store: lapsed, envoyURL: listener.URL, clock: clock,
	})
	refreshes := fakeMentionClock()
	began := refreshes.Now()
	withMentionClaimRefreshOn(t, served, refreshes)
	issue := createInteractionIssue(t, handler, "TEST", "A held lane", "before")
	reached, release := state.stall("s1")
	defer release()

	sending := postMentionOfS1(t, handler, issue.Key, "first")
	testwait.Receive(t, "the first comment's send to reach the listener, which stalls it", reached)
	queued := []string{
		postMentionOfS1(t, handler, issue.Key, "second"),
		postMentionOfS1(t, handler, issue.Key, "third"),
	}
	for _, comment := range queued {
		if !claimedPending(t, database, comment, "session:s1") {
			t.Fatalf("the attempt of %s waiting on the held lane is not held by the sender", comment)
		}
	}
	comments := append([]string{sending}, queued...)
	ageAttempts(t, database, comments...)
	ageQueuedClaims(t, database, served.mentions, claimAgeLiveThroughTheRun(lapse))
	since := databaseNow(t, database.Pool)
	refresh := refreshes.AwaitArmed(t, "the sender's first claim refresh", 1)
	if want := began.Add(mentionClaimRefresh); len(refresh) != 1 || !refresh[0].Equal(want) {
		t.Fatalf("the sender's refresh loop armed %v, want its first refresh alone, at %v", refresh, want)
	}
	if refreshed := refreshedClaims(t, database, queued, "session:s1", since); refreshed != 0 {
		t.Fatalf("%d of the %d queued claims were written again before the refresh loop's clock reached its refresh",
			refreshed, len(queued))
	}
	refreshes.Set(refresh[0])
	awaitRefreshedClaims(t, database, queued, "session:s1", since)
	if err := served.resumeOwedDeliveries(context.Background()); err != nil {
		t.Fatalf("resume the owed deliveries: %v", err)
	}

	release()
	for _, comment := range comments {
		if settled := settledCommentDeliveries(t, database, comment); !allSent(settled) {
			t.Fatalf("comment %s attempts = %#v, want it sent", comment, settled)
		}
	}
	if sent := state.sent(); len(sent) != 3 || !sent[0].is("s1", "first") ||
		!sent[1].is("s1", "second") || !sent[2].is("s1", "third") {
		t.Fatalf("sends = %#v, want each comment sent to s1 once, in the order they were accepted", sent)
	}
}

// The claims written again are what keeps the sweep off a held lane. With nothing writing them -
// the process that queued the sends gone, or its refresh loop stopped - the attempts waiting on
// the lane fall to the delivery sweep as soon as their claims lapse, and its pass sends them past
// the send still in flight, out of the order the comments were accepted.
func TestASweepTakesTheQueuedMentionsOfALaneWhoseClaimsLapsed(t *testing.T) {
	t.Parallel()
	clock := clocktest.Held()
	listener, state := newMentionListenerOn(t, clock.Now)
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
		envoyURL: listener.URL, clock: clock,
	})
	withMentionClaimRefreshOn(t, served, clocktest.Held())
	issue := createInteractionIssue(t, handler, "TEST", "A lapsed lane", "before")
	reached, release := state.stall("s1")
	defer release()

	sending := postMentionOfS1(t, handler, issue.Key, "first")
	testwait.Receive(t, "the first comment's send to reach the listener, which stalls it", reached)
	queued := []string{
		postMentionOfS1(t, handler, issue.Key, "second"),
		postMentionOfS1(t, handler, issue.Key, "third"),
	}
	ageAttempts(t, database, append([]string{sending}, queued...)...)
	ageQueuedClaims(t, database, served.mentions, model.DeliveryClaimLapse+time.Second)
	if err := served.resumeOwedDeliveries(context.Background()); err != nil {
		t.Fatalf("resume the owed deliveries: %v", err)
	}

	for _, comment := range queued {
		if settled := settledCommentDeliveries(t, database, comment); !allSent(settled) {
			t.Fatalf("comment %s attempts = %#v, want the sweep to have sent it", comment, settled)
		}
	}
	swept := state.sent()
	bodies := make([]string, 0, len(swept))
	for _, send := range swept {
		bodies = append(bodies, send.body)
	}
	slices.Sort(bodies)
	if !slices.Equal(bodies, []string{"second", "third"}) {
		t.Fatalf("sends while the lane is still held = %#v, want the sweep's two, ahead of the send in flight", swept)
	}

	release()
	if settled := settledCommentDeliveries(t, database, sending); !allSent(settled) {
		t.Fatalf("the send in flight = %#v, want it sent", settled)
	}
	if sent := state.sent(); len(sent) != 3 || sent[2].body != "first" {
		t.Fatalf("sends = %#v, want the comment accepted first delivered last: the sweep overtook it", sent)
	}
}

// A keyed repeat of a comment whose mention is still waiting on a lane claims that attempt anew
// before it queues it, and the sender takes the claim the repeat wrote over for the send it
// already holds: its next refresh writes that claim again, so the attempt stays this process's
// and the delivery sweep leaves it alone. The repeat queues no second send.
func TestAKeyedRepeatOfAQueuedMentionLeavesTheSenderHoldingTheNewClaim(t *testing.T) {
	t.Parallel()
	clock := clocktest.Held()
	listener, state := newMentionListenerOn(t, clock.Now)
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
		envoyURL: listener.URL, clock: clock,
	})
	withMentionClaimRefreshOn(t, served, clocktest.Held())
	issue := createInteractionIssue(t, handler, "TEST", "A repeated comment", "before")
	reached, release := state.stall("s1")
	defer release()

	postMentionOfS1(t, handler, issue.Key, "first")
	testwait.Receive(t, "the first comment's send to reach the listener, which stalls it", reached)
	keyed := map[string]any{"body": "second", "mentions": []map[string]any{{"target": "session:s1"}}}
	comments := "/api/v1/issues/" + issue.Key + "/comments"
	queued := decodeMentionedComment(t,
		keyedRequest(t, handler, http.MethodPost, comments, keyed, "alice", "mention-queued")).ID
	if !claimedPending(t, database, queued, "session:s1") {
		t.Fatal("the attempt waiting on the held lane is not held by the sender")
	}
	ageQueuedClaims(t, database, served.mentions, model.DeliveryClaimLapse+time.Second)

	repeat := keyedRequest(t, handler, http.MethodPost, comments, keyed, "alice", "mention-queued")
	if repeat.Code != http.StatusCreated || !replayed(repeat) {
		t.Fatalf("the repeat: status=%d body=%s, want the comment replayed", repeat.Code, repeat.Body.String())
	}
	if !claimedPending(t, database, queued, "session:s1") {
		t.Fatal("the repeat left the queued attempt unclaimed")
	}
	claimed := attemptClaimedAt(t, database, queued, "session:s1")

	served.mentions.refreshHeldClaims(context.Background())
	if again := attemptClaimedAt(t, database, queued, "session:s1"); !again.After(claimed) {
		t.Fatalf("the claim on the queued attempt is %v, want it written again past the repeat's %v: "+
			"the sender is holding a claim the repeat replaced", again, claimed)
	}

	release()
	settled := settledCommentDeliveries(t, database, queued)
	if len(settled) != 1 || !allSent(settled) {
		t.Fatalf("the repeated comment's attempts = %#v, want its one attempt sent", settled)
	}
	if sent := state.sent(); len(sent) != 2 || sent[0].body != "first" || sent[1].body != "second" {
		t.Fatalf("sends = %#v, want each comment sent to s1 once, in the order they were accepted", sent)
	}
}

// A person's Retry of a mention whose first attempt is still waiting on a held lane opens the
// attempt that is sent. When the lane reaches the first attempt it is no longer its mention's
// latest, so the lane sends nothing, settles it failed as superseded and gives its claim back:
// the recipient is handed one copy, the Retry's.
func TestARetryWhileTheFirstAttemptIsQueuedLeavesTheRecipientOneCopy(t *testing.T) {
	t.Parallel()
	clock := clocktest.Held()
	listener, state := newMentionListenerOn(t, clock.Now)
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{
		envoyURL: listener.URL, clock: clock,
	})
	issue := createInteractionIssue(t, handler, "TEST", "A retried mention", "before")
	reached, release := state.stall("s1")
	defer release()

	postMentionOfS1(t, handler, issue.Key, "first")
	testwait.Receive(t, "the first comment's send to reach the listener, which stalls it", reached)
	retried := postMentionOfS1(t, handler, issue.Key, "retried")
	if !claimedPending(t, database, retried, "session:s1") {
		t.Fatal("the attempt waiting on the held lane is not held by the sender")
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
	if sent := state.sent(); len(sent) != 2 || sent[0].body != "retried" || sent[1].body != "first" {
		t.Fatalf("sends = %#v, want the Retry's one copy of the retried comment beside the first comment's", sent)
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
	sender := newMentionSenderOnHeld(lifetime, nil,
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
