package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A listener that answers none of a session's lookups, its comment-time lookup or its send's
// recheck, delivers no mention copy: the mention's attempt fails. A session the comment's route or
// its author route reaches must then still hear the comment from that route's copy on its own
// topic, as it does when no mention names it, rather than from no copy at all.
//
// Nothing releases a lookup of s1, so what ends each one is a bound on the server's clock, a fake
// the test moves: the comment's own lookup ends at its bound (mentionLookupTimeout), which the
// test moves the fake to once the stand-in holds that lookup, and each lookup of the mention's
// sender ends at the window the listener client gives it, which the wait for the attempt moves
// the fake to, as it moves it through the take-over's backoffs (settledCommentDeliveriesOn).
func TestASilentListenerStillLeavesTheSessionOneCopyOfTheComment(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		route     string
		replyToS1 bool
	}{
		{name: "the issue's route is the mentioned session", route: "session:s1"},
		{name: "the comment replies in the mentioned session's thread", replyToS1: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := clocktest.New(time.Now())
			var calls listenerCalls
			calls.on(clock)
			listener, state := countedMentionListener(t, &calls)
			_ = state.holdLookups("/v1/registry/s1")
			handler, database, deps := newTestServer(t, testServerOptions{envoyURL: listener.URL, clock: clock})
			issue := createInteractionIssue(t, handler, "TEST", "A silent listener", "before")
			if tc.route != "" {
				if patched := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{
					"route": tc.route,
				}, "alice"); patched.Code != http.StatusOK {
					t.Fatalf("set the route: status=%d body=%s", patched.Code, patched.Body.String())
				}
			}
			input := map[string]any{"body": "Are you there?", "mentions": []map[string]any{{"target": "session:s1"}}}
			if tc.replyToS1 {
				root := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
					"body": "Where should this go?", "actor": map[string]any{"kind": "session", "id": "s1"},
				})
				input["reply_to"] = decodeMentionedComment(t, root).ID
			}
			bound := clock.Now().Add(mentionLookupTimeout)
			posted := postMentionedCommentInBackground(t, handler, issue.Key, input)
			testwait.Until(t, "the stand-in to hold the comment's lookup of s1 (the calls it holds)", func() (int, bool) {
				_, holding := calls.counts()
				return holding, holding == 1
			})
			clock.AwaitArmedAt(t, "the bound of the comment's lookup of s1", bound)
			clock.Set(bound)
			created := decodeMentionedComment(t, testwait.Receive(t, "the comment to answer once its lookup's bound ran out", posted))

			settled := settledCommentDeliveriesOn(t, database, created.ID, clock, &calls)
			if len(settled) != 1 || settled[0].State != "failed" {
				t.Fatalf("the mention to a listener that never answers = %#v, want its one attempt failed", settled)
			}
			if sends := state.sent(); len(sends) != 0 {
				t.Fatalf("the listener took sends %#v, want none: it answered nothing", sends)
			}
			if !publishedToSession(t, deps, issue.Key, created.ID, "s1") {
				t.Fatalf("no event of comment %s was published to %s, and its mention failed: s1 got no copy of the comment",
					created.ID, contracts.LegacyAgentSubject("s1"))
			}
		})
	}
}

func countedMentionListener(t *testing.T, calls *listenerCalls) (*httptest.Server, *mentionListener) {
	t.Helper()
	inner, state := newMentionListener(t)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer calls.took()()
		if r.Method == http.MethodGet {
			state.mu.Lock()
			held := state.heldLookups[r.URL.Path] != nil
			state.mu.Unlock()
			if held {
				defer calls.holding()()
			}
		}
		inner.Config.Handler.ServeHTTP(w, r)
	}))
	testcleanup.Add(t, listener.Close)
	return listener, state
}

func startOutbox(t *testing.T, deps Deps, timers clock.Clock) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		outbox.New(outbox.Deps{
			Store: deps.Store, Publisher: acceptingPublisher{}, Broker: events.NewBroker(),
			Listen: deps.Store.Pool.Listener, Clock: timers,
		}).Run(ctx)
	}()
	return func() {
		cancel()
		testwait.Receive(t, "the outbox to stop", stopped)
	}
}

func publishedToSession(t *testing.T, deps Deps, issueKey, commentID, sessionID string) bool {
	t.Helper()
	stop := startOutbox(t, deps, nil)
	defer stop()
	testwait.Until(t, "the outbox to publish every event of "+issueKey, func() (string, bool) {
		unpublished := unpublishedEvents(t, deps.Store, issueKey)
		return fmt.Sprintf("%d events unpublished", unpublished), unpublished == 0
	})
	rows, err := deps.Store.Pool.Query(context.Background(), `
		select published_destinations from events
		where issue_key = $1 and (payload->>'id' = $2 or payload->>'comment_id' = $2)
	`, issueKey, commentID)
	if err != nil {
		t.Fatalf("read the destinations of comment %s's events: %v", commentID, err)
	}
	defer rows.Close()
	for rows.Next() {
		var destinations []string
		if err := rows.Scan(&destinations); err != nil {
			t.Fatalf("scan destinations: %v", err)
		}
		if slices.Contains(destinations, contracts.LegacyAgentSubject(sessionID)) {
			return true
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read destinations: %v", err)
	}
	return false
}

// A process stopped (or killed) with a comment's mention send queued leaves its attempt pending
// with no claim. Once it has waited a lease, the outbox counts it abandoned and publishes the route
// copy it had held back, and the next process's delivery sweep may also send it. The two must be
// exclusive for one (comment, session): here the outbox acts first, and the session still ends up
// with exactly one copy, whichever of the two delivers it.
func TestAnAbandonedMentionIsDeliveredOnceByTheOutboxOrTheSweepNotBoth(t *testing.T) {
	t.Parallel()
	listener, state := newMentionListener(t)
	stopping, stop := context.WithCancel(t.Context())
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL, lifetime: stopping})
	issue := createInteractionIssue(t, handler, "TEST", "A stopped process's mention", "before")
	if patched := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{
		"route": "session:s1",
	}, "alice"); patched.Code != http.StatusOK {
		t.Fatalf("set the route: status=%d body=%s", patched.Code, patched.Body.String())
	}

	stop()
	stranded := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Accepted while stopping.", "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	if !unclaimedPending(t, database, stranded.ID, "session:s1") {
		t.Fatal("the attempt of a comment accepted while the process stopped was taken")
	}
	ageAttempts(t, database, stranded.ID)

	routeCopy := publishedToSession(t, deps, issue.Key, stranded.ID, "s1")

	if err := served.resumeOwedDeliveries(context.Background()); err != nil {
		t.Fatalf("resume the owed deliveries: %v", err)
	}
	waitForCommentDeliveries(t, database, stranded.ID, "no attempt pending", func(attempts []model.CommentDelivery) bool {
		for _, attempt := range attempts {
			if attempt.State == "pending" {
				return false
			}
		}
		return true
	})

	copies := 0
	if routeCopy {
		copies++
	}
	for _, send := range state.sent() {
		if send.session == "s1" {
			copies++
		}
	}
	if copies != 1 {
		t.Fatalf("s1 received %d copies of the comment (route copy published: %v, mention sends: %#v), want exactly 1",
			copies, routeCopy, state.sent())
	}
}

// A process killed while its mention send was in flight leaves the attempt pending with a claim
// that lapses a lease later, though the send may already have reached the listener: here it did,
// so s1 already holds the comment. Whatever then settles the attempt - the outbox's copy or the
// delivery sweep's resend, which the listener drops as a repeat of the same message - s1 must end
// up with exactly one copy of the comment, not the mention and the route copy both.
func TestAMentionInFlightAtAKillReachesItsSessionOnceAfterTheClaimLapses(t *testing.T) {
	t.Parallel()
	listener, state := newMentionListener(t)
	stopping, stop := context.WithCancel(t.Context())
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL, lifetime: stopping})
	issue := createInteractionIssue(t, handler, "TEST", "A send in flight at a kill", "before")
	if patched := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{
		"route": "session:s1",
	}, "alice"); patched.Code != http.StatusOK {
		t.Fatalf("set the route: status=%d body=%s", patched.Code, patched.Body.String())
	}
	stop()
	const body = "In flight when the process was killed."
	inFlight := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": body, "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	if _, err := database.Pool.Exec(context.Background(), `
		update comment_deliveries set claimed_at = now() - `+model.DeliveryClaimLapseInterval+` - interval '1 second'
		where comment_id = $1
	`, inFlight.ID); err != nil {
		t.Fatalf("lapse the killed process's claim: %v", err)
	}
	ageAttempts(t, database, inFlight.ID)
	landed, err := http.Post(listener.URL+"/v1/messages/send", "application/json",
		strings.NewReader(`{"target_session":"s1","message":"`+body+`"}`))
	if err != nil {
		t.Fatalf("land the killed process's send: %v", err)
	}
	landed.Body.Close()

	routeCopy := publishedToSession(t, deps, issue.Key, inFlight.ID, "s1")
	if err := served.resumeOwedDeliveries(context.Background()); err != nil {
		t.Fatalf("resume the owed deliveries: %v", err)
	}
	waitForCommentDeliveries(t, database, inFlight.ID, "no attempt pending", func(attempts []model.CommentDelivery) bool {
		for _, attempt := range attempts {
			if attempt.State == "pending" {
				return false
			}
		}
		return true
	})

	mentionCopies := map[string]struct{}{}
	for _, send := range state.sent() {
		if send.session == "s1" {
			mentionCopies[send.body] = struct{}{}
		}
	}
	copies := len(mentionCopies)
	if routeCopy {
		copies++
	}
	if copies != 1 {
		t.Fatalf("s1 received %d copies of the comment (route copy published: %v, mention sends: %#v), want exactly 1",
			copies, routeCopy, state.sent())
	}
}

// A process killed after it claimed a mention attempt, before its send reached the listener,
// leaves the attempt pending with a claim that lapses a lease later; the session holds no copy.
// If the listener is silent from then on, the sweep's resend fails too, and the route copy
// is the only way the session can still hear the comment: it must get exactly one copy, as it does
// when the listener is silent and no process was killed.
//
// Nothing releases the resend's lookups of s1, so each ends at the window the listener client
// gives it on the server's clock, a fake: the sweep runs on a goroutine of its own, and the wait
// for the attempt moves the fake to the end of each held lookup's window and through the
// take-over's backoffs (settledCommentDeliveriesOn).
//
// The outbox holds s1's fallback copy back while the mention is owed, releasing its row to be
// read again mentionPendingDelay later on the database's clock, and arms its one retry timer for
// that due time (nextRetry). Its timers run on a fake of their own (outbox.Deps.Clock), which only
// this test moves. The test reads that the timer was armed for the copy's due time, and that the
// due time is the hold's moment plus mentionPendingDelay. Once the resend has failed, it writes
// the copy's due time passed, with no notification, and moves the fake to the earliest deadline
// armed on it less than mentionPendingDelay away, so the outbox's own retry timer reads the copy
// again, or a pass that another event's notification started reaches it first.
func TestAMentionClaimedByAKilledProcessStillReachesItsSessionWhenTheResendFails(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(time.Now())
	var calls listenerCalls
	calls.on(clock)
	listener, state := countedMentionListener(t, &calls)
	stopping, stop := context.WithCancel(t.Context())
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{
		envoyURL: listener.URL, lifetime: stopping, clock: clock,
	})
	issue := createInteractionIssue(t, handler, "TEST", "A claimed send that never landed", "before")
	if patched := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{
		"route": "session:s1",
	}, "alice"); patched.Code != http.StatusOK {
		t.Fatalf("set the route: status=%d body=%s", patched.Code, patched.Body.String())
	}
	stop()
	claimed := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Claimed when the process was killed.", "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	if _, err := database.Pool.Exec(context.Background(), `
		update comment_deliveries set claimed_at = now() - `+model.DeliveryClaimLapseInterval+` - interval '1 second'
		where comment_id = $1
	`, claimed.ID); err != nil {
		t.Fatalf("lapse the killed process's claim: %v", err)
	}
	ageAttempts(t, database, claimed.ID)
	_ = state.holdLookups("/v1/registry/s1")

	outboxClock := clocktest.New(time.Now())
	before := databaseNow(t, database.Pool)
	stopOutbox := startOutbox(t, deps, outboxClock)
	defer stopOutbox()
	awaitPublishedCommentCreated(t, database, claimed.ID)

	destination := contracts.LegacyAgentSubject("s1")
	testwait.Until(t, "the outbox to hold s1's copy back with its retry timer armed for the copy's due time (the copy, and the waits armed on the outbox's clock as the last poll began)",
		func() (heldCopyReading, bool) {
			var waits []time.Duration
			var fired time.Duration
			outboxClock.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
				for _, deadline := range armed {
					waits = append(waits, deadline.Sub(now))
				}
				if len(waits) > 0 && waits[0] == retry.BaseDelay {
					fired = waits[0]
					return armed[0], true
				}
				return time.Time{}, false
			})
			reading := readHeldCopy(t, database, claimed.ID, destination)
			reading.armed, reading.fired = waits, fired
			holding := reading.found && !reading.settled && !reading.due.Before(before.Add(heldCopyDelay))
			return reading, holding && reading.sooner == 0 && slices.ContainsFunc(reading.armed, func(wait time.Duration) bool {
				return wait >= reading.due.Sub(reading.read) && wait < heldCopyDelay && wait != retry.BaseDelay
			})
		})

	swept := make(chan error, 1)
	go func() { swept <- served.resumeOwedDeliveries(context.Background()) }()
	settledCommentDeliveriesOn(t, database, claimed.ID, clock, &calls)
	if err := testwait.Receive(t, "the delivery sweep's pass to return", swept); err != nil {
		t.Fatalf("resume the owed deliveries: %v", err)
	}

	copies := 0
	testwait.Until(t, fmt.Sprintf("the outbox to publish every event of %s and settle every held copy", issue.Key), func() (string, bool) {
		if _, err := database.Pool.Exec(context.Background(), `
			update comment_fallback_copies set next_attempt_at = now()
			where comment_id = $1 and settled_at is null
				and next_attempt_at > now() and next_attempt_at <= now() + make_interval(secs => $2)
		`, claimed.ID, heldCopyDelay.Seconds()); err != nil {
			t.Fatalf("make the held copy of %s due: %v", claimed.ID, err)
		}
		outboxClock.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
			if len(armed) == 0 || armed[0].Sub(now) >= heldCopyDelay {
				return time.Time{}, false
			}
			return armed[0], true
		})
		var unpublished, unsettled int
		if err := database.Pool.QueryRow(context.Background(), `
			select (select count(*) from events where issue_key = $1 and published_at is null),
			       (select count(*) from comment_fallback_copies where comment_id = $2 and settled_at is null)
		`, issue.Key, claimed.ID).Scan(&unpublished, &unsettled); err != nil {
			t.Fatalf("count unpublished events: %v", err)
		}
		return fmt.Sprintf("%d events unpublished, %d held copies unsettled", unpublished, unsettled), unpublished == 0 && unsettled == 0
	})
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*) from events
		        where issue_key = $1 and (payload->>'id' = $2 or payload->>'comment_id' = $2) and $3 = any(published_destinations))
		     + (select count(*) from comment_fallback_copies where comment_id::text = $2 and destination = $3 and published)
	`, issue.Key, claimed.ID, contracts.LegacyAgentSubject("s1")).Scan(&copies); err != nil {
		t.Fatalf("count s1's copies: %v", err)
	}
	for _, send := range state.sent() {
		if send.session == "s1" {
			copies++
		}
	}
	if copies != 1 {
		t.Fatalf("s1 received %d copies of the comment (mention sends: %#v), want exactly 1: its resend failed, so only the route copy can reach it",
			copies, state.sent())
	}
}

const heldCopyDelay = 2 * time.Second

type heldCopyReading struct {
	found, settled bool
	due, read      time.Time
	sooner         int
	armed          []time.Duration
	fired          time.Duration
}

// String says the reading in the words a failed wait prints it in.
func (r heldCopyReading) String() string {
	due := "none"
	if !r.due.IsZero() {
		due = r.due.Sub(r.read).String() + " from the database's now()"
	}
	fired := "none"
	if r.fired != 0 {
		fired = r.fired.String()
	}
	return fmt.Sprintf("found %v, settled %v, due %s, %d back-offs due before it, waits armed on the outbox's clock as this poll began %v, of which it fired %s",
		r.found, r.settled, due, r.sooner, r.armed, fired)
}

func readHeldCopy(t *testing.T, database *store.Store, commentID, destination string) heldCopyReading {
	t.Helper()
	var reading heldCopyReading
	var due *time.Time
	err := database.Pool.QueryRow(context.Background(), `
		select c.next_attempt_at, c.settled_at is not null, now(),
		       (select count(*) from events e
		        where e.published_at is null and e.next_attempt_at is not null
		          and (e.payload ->> 'pending') is distinct from 'true' and e.next_attempt_at < c.next_attempt_at)
		     + (select count(*) from comment_fallback_copies o
		        where o.settled_at is null and o.next_attempt_at < c.next_attempt_at
		          and (o.comment_id, o.destination) <> (c.comment_id, c.destination))
		from comment_fallback_copies c where c.comment_id = $1 and c.destination = $2
	`, commentID, destination).Scan(&due, &reading.settled, &reading.read, &reading.sooner)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return reading
	case err != nil:
		t.Fatalf("read the fallback copy of %s for %s: %v", commentID, destination, err)
	}
	reading.found = true
	if due != nil {
		reading.due = *due
	}
	return reading
}
