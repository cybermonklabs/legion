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

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// takeOverTries drives the fake clock a take-over row's server runs on through a comment's wait for
// a listener take-over before its transaction (resolveThroughTakeover): each lookup the comment
// makes is bounded by mentionLookupTimeout, and each one the take-over answered is followed by a
// backoff. The test moves the clock through every backoff and never through a lookup's bound,
// which would leave that lookup unanswered instead of answered by the stand-in - the outcome a real
// clock gives a loaded machine, and one these rows' comments decide their routes on.
//
// The first backoff and a lookup's bound are one span (takeoverFirstBackoff and
// mentionLookupTimeout are both 250 ms), so for a moment after a try is answered its bound may
// still be pending at the very deadline its backoff is about to be armed for. The stand-in's front
// tells the two apart: as it takes a lookup it notes the clock's reading - the moment that try
// armed its bound and its call's window (dispatchenvoy.CallWindow) - and moves the clock on by
// takeOverTryStep, within which nothing is due, so the backoff that try's answer leads to is armed
// later than the try's own bound.
type takeOverTries struct {
	clock *clocktest.Fake

	mu sync.Mutex
	// taken is the clock's reading as the front took each registry lookup.
	taken []time.Time
	// moved is how many lookups the front had taken when the clock last moved: none at the start,
	// so a takeOverTries drives one comment's lookups, which may reach the front before answer runs.
	moved int
}

// takeOverTryStep is how far the front moves the clock as it takes a lookup: less than any
// deadline the try has armed, so the move fires nothing.
const takeOverTryStep = time.Millisecond

// takeOverServer is a test server whose listener is a take-over stand-in (startTakeOverListener)
// and whose clock is a fake at the take-over window every deployment runs, with the record of the
// lookups the stand-in takes (takeOverTries) through which a comment's wait for the take-over is
// driven. The server calls the stand-in through a front that notes each registry lookup and then
// hands the request to the stand-in, which serves and counts it (takeOverListener.calls) as it
// serves its own.
func takeOverServer(t *testing.T) (*takeOverListener, *takeOverTries, http.Handler, *store.Store) {
	t.Helper()
	listener := startTakeOverListener(t)
	clock := clocktest.New(time.Now())
	listener.calls.on(clock)
	tries := &takeOverTries{clock: clock}
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1" {
			tries.took()
		}
		listener.serve(w, r)
	}))
	t.Cleanup(front.Close)
	handler, database, _ := newTestServer(t, testServerOptions{
		envoyURL: front.URL, clock: clock, takeoverWindow: listenerTakeoverWindow,
	})
	return listener, tries, handler, database
}

// took notes the clock's reading as the front takes a registry lookup and moves the clock on by
// takeOverTryStep. It reads the clock before it takes w.mu, so a SetWhen that reads w.mu under
// the clock's lock (answer) never waits on it.
func (w *takeOverTries) took() {
	now := w.clock.Now()
	w.mu.Lock()
	w.taken = append(w.taken, now)
	w.mu.Unlock()
	w.clock.Advance(takeOverTryStep)
}

// answer waits for a comment's answer on answered while its mention's lookups wait a take-over out,
// moving the clock to each backoff once the try before it has returned: the front has taken a
// lookup since the last move, and neither that lookup's bound nor its call's window is pending any
// longer. A backoff is never further off than takeoverMaxBackoff. The decision and the move are one
// SetWhen, so nothing is armed between them. A try with no answer reads the lookups taken and the
// ones the clock has moved past, and the clock's moment and what is armed on it.
func (w *takeOverTries) answer(t *testing.T, answered <-chan *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	var response *httptest.ResponseRecorder
	testwait.Until(t, "the comment to answer once its mention's lookups had waited the take-over out",
		func() (string, bool) {
			select {
			case response = <-answered:
				return "answered", true
			default:
			}
			var at time.Time
			armed, moved := w.clock.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
				at = now
				w.mu.Lock()
				defer w.mu.Unlock()
				taken := len(w.taken)
				if taken <= w.moved || len(armed) == 0 || armed[0].After(now.Add(takeoverMaxBackoff)) {
					return time.Time{}, false
				}
				last := w.taken[taken-1]
				if slices.ContainsFunc(armed, func(deadline time.Time) bool {
					return deadline.Equal(last.Add(mentionLookupTimeout)) || deadline.Equal(last.Add(dispatchenvoy.CallWindow))
				}) {
					return time.Time{}, false
				}
				w.moved = taken
				return armed[0], true
			})
			w.mu.Lock()
			taken, past := len(w.taken), w.moved
			w.mu.Unlock()
			reading := fmt.Sprintf("no answer; %d lookups taken, the clock moved past %d of them; the clock at %s holds %v armed",
				taken, past, at.Format(time.RFC3339Nano), armed)
			if moved {
				reading += "; moved the clock to " + armed[0].Format(time.RFC3339Nano)
			}
			return reading, false
		})
	return response
}

// A person's comment on an issue routed to session s1 that also mentions s1 reaches s1 once:
// either the mention steers it there and the route fan-out stands aside (suppress_route), or the
// mention does not reach s1 and the route fan-out does. The listener being replaced when the
// comment is written - its registry read answered 503 once - must not make it both: the
// creating transaction decides suppress_route from the mention's pre-commit resolution, so a
// mention that only resolves on the post-commit take-over retry steers s1 a comment the route
// fan-out also delivers, under a different key the listener cannot recognise as a repeat. The
// server runs on a fake clock at the production take-over window, moved through the backoff
// between the comment's two lookups and never through a lookup's bound (takeOverTries).
func TestACommentDuringAListenerTakeOverReachesTheRouteHolderOnce(t *testing.T) {
	t.Parallel()
	listener, tries, handler, database := takeOverServer(t)
	issue := createInteractionIssue(t, handler, "TEST", "Routed take-over", "before")
	if patched := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key,
		map[string]any{"route": "session:s1"}, "alice"); patched.Code != http.StatusOK {
		t.Fatalf("route the issue to s1: status=%d body=%s", patched.Code, patched.Body.String())
	}

	// The listener is starting when the comment's mention is resolved, and answers from then on.
	listener.play(takeOverAnswer{takeOverRegistry, answerJSON(http.StatusServiceUnavailable, `{"error":"service starting"}`)})
	created := decodeMentionedComment(t, tries.answer(t, postMentionedCommentInBackground(t, handler, issue.Key, map[string]any{
		"body": "@s1, please look at this.", "mentions": []map[string]any{{"target": "session:s1"}},
	})))

	// The mention's send runs on the recipient's lane after the response, which answers its
	// attempts pending, so what s1 received is only settled once they are. A lane that waits a
	// take-over out does so on the server's clock, which the wait moves through its backoffs.
	settled := settledCommentDeliveriesOn(t, database, created.ID, tries.clock, &listener.calls)

	var suppressRoute bool
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce((payload->>'suppress_route')::boolean, false)
		from events where type = 'comment.created' and payload->>'id' = $1
	`, created.ID).Scan(&suppressRoute); err != nil {
		t.Fatalf("read the comment's suppress_route: %v", err)
	}
	mentionSends := 0
	for _, send := range listener.published() {
		if send.target == "s1" {
			mentionSends++
		}
	}
	deliveries := eventDeliveries(t, database, "comment.created", created.ID)
	if len(deliveries) != 1 {
		t.Fatalf("comment.created events for %s = %#v, want one", created.ID, deliveries)
	}
	routeSends := 0
	for _, topic := range deliveries[0].Destinations {
		if topic == contracts.LegacyAgentSubject("s1") {
			routeSends++
		}
	}

	attempts := make([]string, 0, len(settled))
	for _, attempt := range settled {
		session := "<none>"
		if attempt.SessionID != nil {
			session = *attempt.SessionID
		}
		attempts = append(attempts, fmt.Sprintf("%s attempt %d %s to %s", attempt.Target, attempt.Attempt, attempt.State, session))
	}
	if heard := mentionSends + routeSends; heard != 1 {
		t.Fatalf("session s1 received the comment %d times, want once: %d mention steer(s) and %d route fan-out(s); "+
			"comment.created suppress_route=%t while the mention's delivery is [%s] - the mention retried through the "+
			"listener take-over after commit and reached s1, but the route suppression was decided from its failed "+
			"pre-commit resolution, so the route holder also gets it",
			heard, mentionSends, routeSends, suppressRoute, strings.Join(attempts, "; "))
	}
	// On the fake clock the take-over ends before the commit whatever the machine's speed, so the
	// mention has resolved s1 by then and the comment.created event leaves the route's copy to it.
	if !suppressRoute {
		t.Fatalf("comment.created suppress_route=false while the mention's delivery is [%s], want true: the mention did not "+
			"resolve s1 through the listener take-over before the comment committed, so the route was decided as if "+
			"the mention reached nobody", strings.Join(attempts, "; "))
	}
}

// Each mention of a session the listener holds no record of waits out the listener take-over
// window before it settles "no live session": the comment's own lookup before its transaction
// starts that window, and the mention's sender, which settles the attempt after the comment has
// answered, tries on inside it (resolveThroughTakeover). Those waits must not stack per mention: a
// comment mentioning several ended sessions has every try its mentions make - the request's own
// before it answers among them - inside one take-over window, well inside the dispatch CLI's 60 s
// request abort, which would otherwise fire after the comment committed and make its retry post the
// comment a second time. The span is the listener's own record of the tries the comment's mentions
// made, from the first registry read to the last, each read on the server's clock: a fake at the
// window every deployment runs, which the test moves through each backoff the tries wait in, so
// neither the test's start of the request nor its wait for the answer counts.
func TestACommentMentioningSeveralEndedSessionsAnswersWithinOneTakeOverWindow(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(time.Now())
	var calls listenerCalls
	calls.on(clock)
	// reads is the server's clock as the listener took each registry read: the mentions' tries.
	var mu sync.Mutex
	var reads []time.Time
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer calls.took()()
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/") {
			mu.Lock()
			reads = append(reads, clock.Now())
			mu.Unlock()
			writeSessionRecordAt(t, w, `[]`, strings.TrimPrefix(r.URL.Path, "/v1/registry/"), clock.Now())
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer listener.Close()
	handler, database, _ := newTestServer(t, testServerOptions{
		envoyURL: listener.URL, clock: clock, takeoverWindow: listenerTakeoverWindow,
	})
	issue := createInteractionIssue(t, handler, "TEST", "Ended sessions", "before")

	ended := []string{"ended-1", "ended-2"}
	mentions := make([]map[string]any, 0, len(ended))
	for _, session := range ended {
		mentions = append(mentions, map[string]any{"target": "session:" + session})
	}
	responses := postMentionedCommentInBackground(t, handler, issue.Key, map[string]any{
		"body": "Did either of you finish this?", "mentions": mentions,
	})
	// The dispatch CLI aborts the request at 60 s (packages/envoy-client/src/dispatch-http.ts).
	const clientAbort = 60 * time.Second
	// The comment looks each mention up before its transaction, bounded by mentionLookupTimeout on
	// the server's clock: a deadline as near as a backoff, which a move of the clock fires while
	// the lookup's request is still on its way to the listener, leaving the mention unanswered
	// rather than answered "no live session". So the clock stays where it is until the comment's
	// attempts are committed, its lookups done; every wait of the request after that is one the
	// move takes it through.
	testwait.Until(t, "the comment's attempts committed", func() (string, bool) {
		var committed int
		if err := database.Pool.QueryRow(context.Background(), `select count(*) from comment_deliveries`).Scan(&committed); err != nil {
			t.Fatalf("count the comment's attempts: %v", err)
		}
		return fmt.Sprintf("%d attempts committed, of the %d mentions", committed, len(ended)), committed >= len(ended)
	})
	response := answerWhileCallsAreHeld(t, clock, &calls, responses)
	created := decodeMentionedComment(t, response)
	if len(created.Deliveries) != len(ended) {
		t.Fatalf("deliveries = %#v, want one per mention", created.Deliveries)
	}
	// The response answers every attempt pending: each mention's send runs on its recipient's
	// lane after it, and settles there with the resolution the ended session gave.
	for _, attempt := range created.Deliveries {
		if attempt.State != "pending" {
			t.Fatalf("delivery = %#v, want it answered pending: the mention is sent after the response", attempt)
		}
	}
	settled := settledCommentDeliveriesOn(t, database, created.ID, clock, &calls)
	if len(settled) != len(ended) {
		t.Fatalf("settled deliveries = %#v, want one per mention", settled)
	}
	for index, attempt := range settled {
		want := "no live session " + ended[index]
		if attempt.State != "failed" || attempt.Error == nil || *attempt.Error != want {
			t.Fatalf("delivery = %#v, want failed with %q: the mentioned session is ended", attempt, want)
		}
	}
	mu.Lock()
	tries := slices.Clone(reads)
	mu.Unlock()
	// A comment whose mentions made no try took no take-over wait at all.
	var took time.Duration
	if len(tries) > 0 {
		took = tries[len(tries)-1].Sub(tries[0])
	}
	if took > listenerTakeoverWindow {
		t.Fatalf("the comment mentioning %d ended sessions had its mentions make their listener tries over %v, want within %v: "+
			"each mention waited out its own %v take-over window one after another, so the wait grows with every "+
			"mention and the dispatch CLI's %v abort fires after the comment committed",
			len(ended), took, listenerTakeoverWindow, listenerTakeoverWindow, clientAbort)
	}
}

// mentionBackoffClock names the sleeps separately from lookup deadlines: the first backoff and
// a lookup's bound are both 250 ms, so the pending deadlines alone cannot tell them apart.
type mentionBackoffClock struct {
	*clocktest.Fake
	t        *testing.T
	sleeping chan time.Time
}

func (c *mentionBackoffClock) Sleep(ctx context.Context, d time.Duration) error {
	select {
	case c.sleeping <- c.Now().Add(d):
	case <-ctx.Done():
		return ctx.Err()
	}
	return c.Fake.Sleep(ctx, d)
}

// A refused lookup must end with its listener's refusal, never a deadline fired by the driver.
// Check before the caller's cancel, so a premature clock move fails even if later delivery repairs
// the missing creation-time resolution and the route assertions still pass.
func (c *mentionBackoffClock) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	lookup, cancel := c.Fake.WithTimeout(ctx, d)
	if d != mentionLookupTimeout {
		return lookup, cancel
	}
	return lookup, func() {
		if err := lookup.Err(); err != nil {
			c.t.Errorf("mention lookup released with an expired context: %v", err)
		}
		cancel()
	}
}

// A comment on an issue routed to s1 that mentions s1, written while the listener is replaced
// for longer than the take-over window, decides its route on the mention's failed resolution: the
// mention reached nobody, so suppress_route stays off and the route fan-out carries the comment to
// s1. A sender that dies before it settles that mention leaves attempt 1 pending, holding the
// resolve error the decision was made on. Whoever finishes the attempt later - the delivery
// sweep, or a person's Retry of the pending attempt - must settle it with that resolution: s1
// answers by then, and a mention resolved afresh steers s1 the comment under the mention's own
// key, beside the route's frame the listener cannot recognise it as a repeat of.
func TestAResumedMentionOfARoutedCommentReachesTheRouteHolderOnce(t *testing.T) {
	t.Parallel()
	listener := startTakeOverListener(t)
	start := time.Now()
	clock := &mentionBackoffClock{Fake: clocktest.New(start), t: t, sleeping: make(chan time.Time, 2)}
	handler, database, deps := newTestServer(t, testServerOptions{envoyURL: listener.server.URL, clock: clock})
	direct := directServer(deps)
	issue := createInteractionIssue(t, handler, "TEST", "Routed resume", "before")
	if patched := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key,
		map[string]any{"route": "session:s1"}, "alice"); patched.Code != http.StatusOK {
		t.Fatalf("route the issue to s1: status=%d body=%s", patched.Code, patched.Body.String())
	}

	// Both comments are written during one take-over that outlasts the window, so each mention's
	// resolution runs the window out before its comment commits.
	listener.refuse(true)
	responses := make([]*httptest.ResponseRecorder, 2)
	var writes sync.WaitGroup
	for index := range responses {
		writes.Go(func() {
			responses[index] = postMentionedComment(t, handler, issue.Key, map[string]any{
				"body":     fmt.Sprintf("@s1, look at this (%d).", index),
				"mentions": []map[string]any{{"target": "session:s1"}},
			})
		})
	}
	finished := make(chan struct{})
	go func() {
		writes.Wait()
		close(finished)
	}()
	var sleeping []time.Time
	testwait.Until(t, "both comments to run out the take-over window (the armed deadlines)", func() ([]time.Time, bool) {
		select {
		case <-finished:
			return clock.Armed(), true
		default:
		}
		for len(sleeping) < len(responses) {
			select {
			case at := <-clock.sleeping:
				sleeping = append(sleeping, at)
			default:
				return clock.Armed(), false
			}
		}
		// Every lookup has returned before its Sleep observation. Wait for both actual sleep
		// timers too, under the lock that starts the move, rather than cutting a lookup whose
		// request has not yet reached the listener.
		armed, moved := clock.SetWhen(func(_ time.Time, armed []time.Time) (time.Time, bool) {
			if !slices.Equal(armed, sleeping) {
				return time.Time{}, false
			}
			return armed[0], true
		})
		if moved {
			sleeping = sleeping[:0]
		}
		return armed, false
	})
	if took := clock.Now().Sub(start); took != deps.ListenerTakeoverWindow {
		t.Fatalf("pre-commit take-over used %s, want the whole %s window", took, deps.ListenerTakeoverWindow)
	}
	listener.refuse(false)
	comments := make([]mentionedCommentRead, len(responses))
	for index, response := range responses {
		comments[index] = decodeMentionedComment(t, response)
	}

	// heard is how many times s1 has received comment: the mention sends the listener published
	// under the comment's key since the last play, and the route fan-out of its comment.created.
	heard := func(comment mentionedCommentRead) (mentionSends, routeSends int) {
		t.Helper()
		for _, send := range listener.published() {
			if send.target == "s1" && strings.HasPrefix(send.key, comment.ID+":") {
				mentionSends++
			}
		}
		deliveries := eventDeliveries(t, database, "comment.created", comment.ID)
		if len(deliveries) != 1 {
			t.Fatalf("comment.created events for %s = %#v, want one", comment.ID, deliveries)
		}
		for _, topic := range deliveries[0].Destinations {
			if topic == contracts.LegacyAgentSubject("s1") {
				routeSends++
			}
		}
		return mentionSends, routeSends
	}
	for _, comment := range comments {
		if mentionSends, routeSends := heard(comment); mentionSends != 0 || routeSends != 1 {
			t.Fatalf("comment %s reached s1 by %d mention send(s) and %d route fan-out(s), want the route alone: "+
				"its mention's resolution ran the take-over window out before the commit", comment.ID, mentionSends, routeSends)
		}
	}

	finish := []struct {
		name    string
		comment mentionedCommentRead
		run     func(t *testing.T)
	}{
		{"the delivery sweep", comments[0], func(t *testing.T) {
			// strandStoredAttempt leaves the attempt as main's sweep requires an owed one: created
			// over a minute ago, under a claim long lapsed.
			if err := direct.resumeOwedDeliveries(context.Background()); err != nil {
				t.Fatalf("delivery sweep pass: %v", err)
			}
		}},
		{"a person's Retry", comments[1], func(t *testing.T) {
			retry := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comments[1].ID+"/deliveries",
				map[string]any{"delivery": "steer"}, "alice")
			if retry.Code != http.StatusCreated {
				t.Fatalf("retry the pending attempt: status=%d body=%s", retry.Code, retry.Body.String())
			}
		}},
	}
	for _, tc := range finish {
		t.Run(tc.name, func(t *testing.T) {
			// The comment's sender died before it settled attempt 1, its claim long lapsed.
			strandStoredAttempt(t, database, "comment_deliveries", "comment_id", tc.comment.ID, "'5 minutes'", "'5 minutes'")
			listener.play()
			tc.run(t)

			mentionSends, routeSends := heard(tc.comment)
			states := attemptStates(t, database, "comment_deliveries", "comment_id", tc.comment.ID)
			if heardTimes := mentionSends + routeSends; heardTimes != 1 {
				t.Fatalf("session s1 received the comment %d times, want once: %d mention steer(s) and %d route "+
					"fan-out(s), attempts %v - the finished attempt resolved the mention afresh after the route was "+
					"decided on its failed resolution", heardTimes, mentionSends, routeSends, states)
			}
			if !slices.Equal(states, []string{"1:failed"}) {
				t.Fatalf("attempts = %v, want attempt 1 alone, settled failed with the resolution the route was decided on", states)
			}
		})
	}
}

// receivedDuringTakeOver posts alice's comment on issueKey mentioning s1, with input's fields beside
// the body and the mention, while the listener is starting - its registry read answers 503 once,
// and it answers from then on - and returns how many times s1 received the comment: the mention
// steers the listener published to s1, and the comment.created event's fan-outs to s1's own topic.
// attempts describes the mention's delivery attempts, for a failure. pinned is the session the
// comment.created event's mention of s1 names - the one the mention's resolution before the commit
// reached, which the outbox's session routes leave s1's copy to - and "" when it names none. The
// comment waits the take-over out on the server's fake clock, which tries moves through the
// backoff between its two lookups.
func receivedDuringTakeOver(
	t *testing.T, listener *takeOverListener, tries *takeOverTries, handler http.Handler, database *store.Store,
	issueKey string, input map[string]any,
) (mentionSends, fanOuts int, pinned, attempts string) {
	t.Helper()
	body := map[string]any{"body": "@s1, please look at this.", "mentions": []map[string]any{{"target": "session:s1"}}}
	for field, value := range input {
		body[field] = value
	}
	listener.play(takeOverAnswer{takeOverRegistry, answerJSON(http.StatusServiceUnavailable, `{"error":"service starting"}`)})
	created := decodeMentionedComment(t, tries.answer(t, postMentionedCommentInBackground(t, handler, issueKey, body)))

	// The mention's send runs on s1's lane after the response, and the outbox holds the
	// comment.created event while its attempt is live: both are read once it has settled. A lane
	// that waits a take-over out does so on the server's clock, which the wait moves through its
	// backoffs.
	settled := settledCommentDeliveriesOn(t, database, created.ID, tries.clock, &listener.calls)

	for _, send := range listener.published() {
		if send.target == "s1" {
			mentionSends++
		}
	}
	deliveries := eventDeliveries(t, database, "comment.created", created.ID)
	if len(deliveries) != 1 {
		t.Fatalf("comment.created events for %s = %#v, want one", created.ID, deliveries)
	}
	for _, topic := range deliveries[0].Destinations {
		if topic == contracts.LegacyAgentSubject("s1") {
			fanOuts++
		}
	}
	described := make([]string, 0, len(settled))
	for _, attempt := range settled {
		session := "<none>"
		if attempt.SessionID != nil {
			session = *attempt.SessionID
		}
		described = append(described, fmt.Sprintf("%s attempt %d %s to %s", attempt.Target, attempt.Attempt, attempt.State, session))
	}
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce((
			select mention ->> 'session_id' from jsonb_array_elements(payload -> 'mentions') as mention
			where mention ->> 'target' = 'session:s1' limit 1
		), '')
		from events where type = 'comment.created' and payload ->> 'id' = $1
	`, created.ID).Scan(&pinned); err != nil {
		t.Fatalf("read the session the comment.created event's mention of s1 names: %v", err)
	}
	return mentionSends, fanOuts, pinned, strings.Join(described, "; ")
}

// A person's comment on an issue that session s1 claims and that has no route reaches s1 from the
// claimant route (the outbox's addClaimantRoute) unless the comment's mention of s1 delivered
// it. A mention that only resolves on its post-commit take-over retry names no session in the
// comment.created payload, so the claimant route cannot leave s1's copy to it: the comment must
// resolve its mentions through the take-over before it commits, as a routed issue's comment does.
func TestACommentDuringAListenerTakeOverReachesTheClaimantOnce(t *testing.T) {
	t.Parallel()
	listener, tries, handler, database := takeOverServer(t)
	issue := createInteractionIssue(t, handler, "TEST", "Claimed take-over", "before")
	if _, err := database.Pool.Exec(context.Background(), `
		update issues set claimed_by = '{"kind":"session","id":"s1"}'::jsonb, claimed_at = now() where key = $1
	`, issue.Key); err != nil {
		t.Fatalf("claim the issue for s1: %v", err)
	}

	mentionSends, fanOuts, pinned, attempts := receivedDuringTakeOver(t, listener, tries, handler, database, issue.Key, nil)
	if heard := mentionSends + fanOuts; heard != 1 {
		t.Fatalf("session s1 received the comment %d times, want once: %d mention steer(s) and %d claimant fan-out(s) "+
			"while the mention's delivery is [%s] - the mention committed unresolved and retried through the listener "+
			"take-over after commit, so the claimant route found no mentioned session to leave s1's copy to",
			heard, mentionSends, fanOuts, attempts)
	}
	if pinned != "s1" {
		t.Fatalf("the comment.created event's mention of s1 names session %q while the mention's delivery is [%s], want s1: "+
			"the mention did not resolve s1 through the listener take-over before the comment committed, so the claimant "+
			"route was decided as if the mention reached nobody", pinned, attempts)
	}
}

// A person's reply on an ask's thread reaches every session that follows the ask - its asker s1
// here - from the follower route (the outbox's addFollowerRoutes) unless the reply's mention
// of s1 delivered it. The reply names the ask, not a comment to reply to, so it is in a thread with
// an agent even with no route, no reply_to, no anchor and no document: it must resolve its mentions
// through the take-over before it commits too.
func TestAnAskReplyDuringAListenerTakeOverReachesTheFollowerOnce(t *testing.T) {
	t.Parallel()
	listener, tries, handler, database := takeOverServer(t)
	issue := createInteractionIssue(t, handler, "TEST", "Ask thread take-over", "before")
	askResponse := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which approach?", "actor": map[string]any{"kind": "session", "id": "s1"},
	})
	if askResponse.Code != http.StatusCreated {
		t.Fatalf("s1 asks: status=%d body=%s", askResponse.Code, askResponse.Body.String())
	}
	ask := decodeBody[model.Ask](t, askResponse)

	mentionSends, fanOuts, pinned, attempts := receivedDuringTakeOver(t, listener, tries, handler, database, issue.Key,
		map[string]any{"ask_id": ask.ID})
	if heard := mentionSends + fanOuts; heard != 1 {
		t.Fatalf("session s1 received the reply %d times, want once: %d mention steer(s) and %d follower fan-out(s) "+
			"while the mention's delivery is [%s] - the mention committed unresolved and retried through the listener "+
			"take-over after commit, so the follower route found no mentioned session to leave s1's copy to",
			heard, mentionSends, fanOuts, attempts)
	}
	if pinned != "s1" {
		t.Fatalf("the comment.created event's mention of s1 names session %q while the mention's delivery is [%s], want s1: "+
			"the mention did not resolve s1 through the listener take-over before the reply committed, so the follower "+
			"route was decided as if the mention reached nobody", pinned, attempts)
	}
}

// A person's comment on an issue with no route and no session claimant reaches every session the
// issue's primary document credits - s1, which wrote it, here - from the primary document route
// (the outbox's addPrimaryDocumentAuthors) unless the comment's mention of s1 delivered it. A
// comment on the issue's conversation is on no document itself, so it must resolve its mentions
// through the take-over before it commits once the issue's primary document credits a session.
func TestACommentDuringAListenerTakeOverReachesThePrimaryDocumentAuthorOnce(t *testing.T) {
	t.Parallel()
	listener, tries, handler, database := takeOverServer(t)
	issue := createInteractionIssue(t, handler, "TEST", "Spec author take-over", "before")
	if _, err := database.Pool.Exec(context.Background(), `
		update artifacts set created_by = '{"kind":"session","id":"s1"}'::jsonb where id = $1
	`, issue.PrimaryArtifactID); err != nil {
		t.Fatalf("credit s1 with the issue's primary document: %v", err)
	}

	mentionSends, fanOuts, pinned, attempts := receivedDuringTakeOver(t, listener, tries, handler, database, issue.Key, nil)
	if heard := mentionSends + fanOuts; heard != 1 {
		t.Fatalf("session s1 received the comment %d times, want once: %d mention steer(s) and %d primary document "+
			"author fan-out(s) while the mention's delivery is [%s] - the mention committed unresolved and retried "+
			"through the listener take-over after commit, so the author route found no mentioned session to leave "+
			"s1's copy to", heard, mentionSends, fanOuts, attempts)
	}
	if pinned != "s1" {
		t.Fatalf("the comment.created event's mention of s1 names session %q while the mention's delivery is [%s], want s1: "+
			"the mention did not resolve s1 through the listener take-over before the comment committed, so the primary "+
			"document author route was decided as if the mention reached nobody", pinned, attempts)
	}
}

// A listener that holds the session in its registry and answers its sends "no live session" is a
// listener being replaced mid-send (retryableDeliveryFailure), so the mention's sender tries
// again inside the take-over window and settles with the last try's answer. That sender is this
// branch's lane, which runs after the comment's 201 rather than inside the request, so the
// attempt settles about one window after the response: the proof the repository runs over the
// real binary (scripts/e2e/dispatch-claimant-delivery.sh, mention-failed-claimant and
// mention-failed-follower) waits that long for the row, and the outbox publishes the session's
// own copy once it is failed. The server runs the window every deployment runs on a fake clock,
// which the test moves through each backoff between two tries (settledCommentDeliveriesOn); the
// tries and the settle are read on it.
func TestAMentionWhoseSendsTheListenerRefusesSettlesFailedAfterTheTakeOverWindow(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(time.Now())
	var calls listenerCalls
	calls.on(clock)
	var mu sync.Mutex
	var sends []string
	// sent is the server's clock as the listener took each send: the sender's tries.
	var sent []time.Time
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer calls.took()()
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
			// The registry still holds s1: only its sends are refused.
			writeSessionRecordAt(t, w, `[{"session_id":"s1","title":"planner","capabilities":["steer"]}]`, "s1", clock.Now())
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var request struct {
				IdempotencyKey string `json:"idempotency_key"`
			}
			_ = json.NewDecoder(r.Body).Decode(&request)
			mu.Lock()
			sends = append(sends, request.IdempotencyKey)
			sent = append(sent, clock.Now())
			mu.Unlock()
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"no live session s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer listener.Close()
	handler, database, _ := newTestServer(t, testServerOptions{
		envoyURL: listener.URL, clock: clock, takeoverWindow: listenerTakeoverWindow,
	})
	issue := createInteractionIssue(t, handler, "TEST", "Refused sends", "before")

	// The comment's own lookup starts the mention's take-over window (resolveThroughTakeover) on
	// the clock, which nothing moves while the request runs.
	started := clock.Now()
	created := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "@s1, the listener will refuse every send of this.", "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	for _, attempt := range created.Deliveries {
		if attempt.State != "pending" {
			t.Fatalf("the comment answered %#v, want its attempt pending: the mention is sent after the response", attempt)
		}
	}
	settled := settledCommentDeliveriesOn(t, database, created.ID, clock, &calls)
	// The sender arms nothing once it settles, so the clock has stayed at its last try since.
	settledAfter := clock.Now().Sub(started)
	if len(settled) != 1 || settled[0].State != "failed" ||
		settled[0].Error == nil || *settled[0].Error != "no live session s1" {
		t.Fatalf("the refused mention settled %#v, want attempt 1 failed with the listener's own answer", settled)
	}

	mu.Lock()
	tries, at := slices.Clone(sends), slices.Clone(sent)
	mu.Unlock()
	key := created.ID + ":session:s1:steer"
	if len(tries) < 2 || slices.ContainsFunc(tries, func(k string) bool { return k != key }) {
		t.Fatalf("the listener took sends %#v, want more than one, every one under the mention's key %q: a send "+
			"the listener answers \"no live session\" is tried again inside the take-over window", tries, key)
	}
	// The sender stops once the next try would start past the window (takeoverRetry.again), so
	// the settle lands inside it; what it may not do is try again before its first backoff. The
	// listener took each try, so the span between the first two is the sender's own wait.
	if waited := at[1].Sub(at[0]); waited < takeoverFirstBackoff {
		t.Fatalf("the listener took the sender's second try %v after its first, want at least the first backoff of "+
			"%v: its sender tried again at once instead of waiting", waited, takeoverFirstBackoff)
	}
	if settledAfter < takeoverFirstBackoff || settledAfter > listenerTakeoverWindow {
		t.Fatalf("the attempt settled %v after the comment, want between the first backoff (%v) and the take-over "+
			"window (%v): its sender settled on the first refusal instead of trying again, or tried on past the window",
			settledAfter, takeoverFirstBackoff, listenerTakeoverWindow)
	}
}

// A send taken from a held lane starts its take-over window when its whole delivery starts, not
// before its wait: the wait for an earlier event has no bound, and a window that started before it
// would close before the try it paces, so the listener's first take-over answer ("no live
// session") would settle the attempt failed with no try again, and the session would get the
// outbox's plain copy instead of the mention. Two comments to s1 wait behind the issue's earlier
// events on one held lane - the first's send parked, the second's queued behind it - and the
// events are then published. In one row the first's send meets one take-over answer, in the other
// the second's does, each after a wait longer than the window: each send must try again and be
// sent, and s1 takes the two in order. The control in the same run waits no time. The code before
// started the first's window when its send parked and the second's when its comment was written,
// so both rows past the window settle that attempt failed. The server runs the window every
// deployment runs on a fake clock, which the test moves past the window for the wait and then
// through the take-over's backoff (settledCommentDeliveriesOn). The sender's parks end when the
// test calls the timer it took from the sender (after), so they run on no clock; the moments the
// sender stamps a held send with stay on its own clock, the real one, as no row reads them.
func TestASendTakenFromAHeldLaneStartsItsTakeOverWindowAtItsDelivery(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		wait time.Duration
		// refused is the body of the comment whose send the listener answers once as a listener
		// being replaced.
		refused string
	}{
		{name: "control: the first's send, after no wait", wait: 0, refused: "the first"},
		{name: "the first's send, parked past the window", wait: listenerTakeoverWindow + 500*time.Millisecond, refused: "the first"},
		{name: "the second's send, queued past the window", wait: listenerTakeoverWindow + 500*time.Millisecond, refused: "the second"},
	} {
		t.Run(row.name, func(t *testing.T) {
			var mu sync.Mutex
			var took []string
			answered := false
			clock := clocktest.New(time.Now())
			var calls listenerCalls
			calls.on(clock)
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer calls.took()()
				switch {
				case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
					writeSessionRecordAt(t, w, `[{"session_id":"s1","title":"planner","capabilities":["steer"]}]`, "s1", clock.Now())
				case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
					var request struct {
						Message string `json:"message"`
					}
					if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
						t.Errorf("decode mention send: %v", err)
					}
					mu.Lock()
					defer mu.Unlock()
					if request.Message == row.refused && !answered {
						answered = true
						w.WriteHeader(http.StatusNotFound)
						_, _ = w.Write([]byte(`{"error":"no live session s1"}`))
						return
					}
					took = append(took, request.Message)
					_, _ = w.Write([]byte(`{"event_id":"mention-envelope","recipient":"s1"}`))
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer listener.Close()
			handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
				envoyURL: listener.URL, outboxPublishes: true, clock: clock, takeoverWindow: listenerTakeoverWindow,
			})
			// The claim refreshes run every production period on a fake no one moves, so none
			// comes; each try renews its own claim.
			withMentionClaimRefreshOn(t, served, clocktest.Held())
			sender := served.mentions
			timers := make(chan func(), 4)
			sender.mu.Lock()
			sender.after = func(_ time.Duration, f func()) { timers <- f }
			sender.mu.Unlock()

			// No outbox runs, so the issue's earlier events stay unsent: the first comment's send
			// parks behind them, its timer left to the test, and the second queues behind it on
			// the held lane.
			issue := createInteractionIssue(t, handler, "TEST", "A held lane's take-over windows", "before")
			first := postMentionOfS1(t, handler, issue.Key, "the first")
			unpark := testwait.Receive(t, "the first send's park to start its timer", timers)
			second := postMentionOfS1(t, handler, issue.Key, "the second")
			held := heldLane(laneKey{recipient: "session:s1"}, issue.Key)
			waitUntil(t, "both sends on the issue's held lane", func() bool {
				sender.mu.Lock()
				defer sender.mu.Unlock()
				return len(sender.lanes[held]) == 2
			})
			clock.Advance(row.wait)
			publishIssueEvents(t, database, issue.Key)
			unpark()
			settledCommentDeliveriesOn(t, database, first, clock, &calls)
			settledCommentDeliveriesOn(t, database, second, clock, &calls)

			states := append(attemptStates(t, database, "comment_deliveries", "comment_id", first),
				attemptStates(t, database, "comment_deliveries", "comment_id", second)...)
			mu.Lock()
			bodies, refused := slices.Clone(took), answered
			mu.Unlock()
			t.Logf("after a wait of %v, %q met one take-over answer (%t); the attempts %v; s1 took %q",
				row.wait, row.refused, refused, states, bodies)
			if !refused {
				t.Fatalf("no send of %q met the take-over answer, want one", row.refused)
			}
			if !slices.Equal(states, []string{"1:sent", "1:sent"}) || !slices.Equal(bodies, []string{"the first", "the second"}) {
				t.Fatalf("after a wait of %v and one take-over answer to %q, the attempts are %v and s1 took %q, "+
					"want both sent, the first first: the send's take-over window closed before its try",
					row.wait, row.refused, states, bodies)
			}
		})
	}
}
