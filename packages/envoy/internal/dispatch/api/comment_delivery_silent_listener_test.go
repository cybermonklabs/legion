package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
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
			// Never released: every lookup of s1 waits until its caller gives up.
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
			// The comment looks s1 up before its transaction, bounded by mentionLookupTimeout on the
			// server's clock, which is armed before the lookup's request leaves. The clock moves to
			// that bound once the stand-in holds the lookup: moved sooner, it would end a lookup the
			// listener never saw, which is no silent listener's doing.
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

// countedMentionListener is newMentionListener with every call it serves counted on calls, for a
// test whose server runs on the fake clock calls is on (stepListenerWaits). A lookup of a path
// holdLookups holds counts as one the stand-in holds (listenerCalls.holding): nothing releases it
// in such a test, so only a bound on that clock ends it.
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
	t.Cleanup(listener.Close)
	return listener, state
}

// startOutbox runs the outbox beside the test, publishing through acceptingPublisher, and
// answers stop, which ends it and waits for it to return (testwait.Receive).
func startOutbox(t *testing.T, deps Deps) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		outbox.New(outbox.Deps{
			Store: deps.Store, Publisher: acceptingPublisher{}, Broker: events.NewBroker(),
			Listen: deps.Store.Pool.Listener,
		}).Run(ctx)
	}()
	return func() {
		cancel()
		testwait.Receive(t, "the outbox to stop", stopped)
	}
}

// publishedToSession runs the outbox until every event of issueKey is published, a wait whose one
// bound is the test binary's deadline (testwait.Until), then reports whether any event about
// commentID (its comment.created, a comment.delivery, any other) was published to the session's own
// topic.
func publishedToSession(t *testing.T, deps Deps, issueKey, commentID, sessionID string) bool {
	t.Helper()
	stop := startOutbox(t, deps)
	defer stop()
	testwait.Until(t, "the outbox to publish every event of "+issueKey, func() (string, bool) {
		var unpublished int
		if err := deps.Store.Pool.QueryRow(context.Background(),
			`select count(*) from events where issue_key = $1 and published_at is null`, issueKey).Scan(&unpublished); err != nil {
			t.Fatalf("count unpublished events of %s: %v", issueKey, err)
		}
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

	// The process is stopping: the comment commits and its send never starts.
	stop()
	stranded := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Accepted while stopping.", "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	if !unclaimedPending(t, database, stranded.ID, "session:s1") {
		t.Fatal("the attempt of a comment accepted while the process stopped was taken")
	}
	ageAttempts(t, database, stranded.ID)

	// The outbox reaches the comment first.
	routeCopy := publishedToSession(t, deps, issue.Key, stranded.ID, "s1")

	// Then the next process's delivery sweep runs.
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
	// The killed process claimed the attempt and its send reached the listener; it died before it
	// recorded the outcome, and its claim has lapsed.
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

	// The listener stores one message per (session, text): a resend of what already landed is a
	// repeat it drops, so distinct texts count copies.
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
// take-over's backoffs (stepListenerWaits). The outbox holds s1's copy back while the resend runs
// and reads it again mentionPendingDelay later, a wait on the database's clock: the test's last
// wait writes that wait passed on the copy's row and wakes the outbox, rather than wait it out.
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
	// From now on the listener answers nothing.
	_ = state.holdLookups("/v1/registry/s1")

	// The outbox runs from here on; it gets the comment before the next process's first pass.
	stopOutbox := startOutbox(t, deps)
	defer stopOutbox()
	testwait.Until(t, "the outbox to publish the comment.created of "+claimed.ID+" (published)", func() (bool, bool) {
		var published bool
		if err := database.Pool.QueryRow(context.Background(), `
			select published_at is not null from events where type = 'comment.created' and payload->>'id' = $1
		`, claimed.ID).Scan(&published); err != nil {
			t.Fatalf("read comment.created: %v", err)
		}
		return published, published
	})

	swept := make(chan error, 1)
	go func() { swept <- served.resumeOwedDeliveries(context.Background()) }()
	waitForCommentDeliveries(t, database, claimed.ID, "no attempt pending", func(attempts []model.CommentDelivery) bool {
		stepListenerWaits(clock, &calls)
		for _, attempt := range attempts {
			if attempt.State == "pending" {
				return false
			}
		}
		return true
	})
	if err := testwait.Receive(t, "the delivery sweep's pass to return", swept); err != nil {
		t.Fatalf("resume the owed deliveries: %v", err)
	}

	// The outbox held s1's copy back while the resend ran, releasing its row for mentionPendingDelay
	// (2 s) on the database's clock, as the route roster's TTL is judged there (expireStoredRoster):
	// no clock of the server's reaches that wait, so each pass of this wait that finds the copy held
	// back writes it due now and wakes the outbox as an insert of events does (migration 0107's
	// notify on dispatch_events), and the outbox's next pass reads the row. The write moves when the
	// copy is read and nothing of what it is: that pass decides it by the mention's attempts as any
	// pass does, so the count below still holds s1 to exactly one copy. A row a pass has claimed is
	// due fallbackClaim (a minute) out and is that pass's to record, which writes only a row still
	// at its claim, so the write leaves alone any row due more than 2 s out; a pass that finds no
	// held copy writes nothing and wakes nothing.
	copies := 0
	testwait.Until(t, fmt.Sprintf("the outbox to publish every event of %s and settle every held copy", issue.Key), func() (string, bool) {
		if _, err := database.Pool.Exec(context.Background(), `
			with held as (
				update comment_fallback_copies set next_attempt_at = now()
				where comment_id = $1 and settled_at is null
					and next_attempt_at > now() and next_attempt_at <= now() + interval '2 seconds'
				returning 1
			)
			select pg_notify($2, '') from held
		`, claimed.ID, EventsChannel); err != nil {
			t.Fatalf("make the held copy of %s due: %v", claimed.ID, err)
		}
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
