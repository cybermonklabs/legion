package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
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

// startOutbox runs the outbox beside the test, publishing through acceptingPublisher with its
// timers on timers (outbox.Deps.Clock; nil is the real clock), and answers stop, which ends it and
// waits for it to return (testwait.Receive).
func startOutbox(t *testing.T, deps Deps, timers clock.Clock) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		outbox.New(outbox.Deps{
			Store: deps.Store, Publisher: acceptingPublisher{}, Broker: deps.Events,
			Listen: deps.Store.Pool.Listener, Clock: timers, Intents: relayOf(deps),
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
