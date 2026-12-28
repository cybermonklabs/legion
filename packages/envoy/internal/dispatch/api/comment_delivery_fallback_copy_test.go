package api

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/session"
	envoystore "github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A listener that answers delivers the mention to the session the comment's route or its author
// route also reaches, and that session hears the comment once, from the mention: no event of the
// comment is published to its own topic, the copy the silent listener's failed mention gets
// (TestASilentListenerStillLeavesTheSessionOneCopyOfTheComment) included.
func TestALiveListenerLeavesTheMentionedSessionTheMentionsCopyAlone(t *testing.T) {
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
			listener, state := newMentionListener(t)
			handler, database, deps := newTestServer(t, testServerOptions{envoyURL: listener.URL, envoyTimeout: time.Second, relay: true})
			issue := createInteractionIssue(t, handler, "TEST", "A live listener", "before")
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
			created := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, input))

			settled := settledCommentDeliveries(t, database, created.ID)
			if len(settled) != 1 || settled[0].State != "sent" || settled[0].SessionID == nil || *settled[0].SessionID != "s1" {
				t.Fatalf("the mention to a listener that answers = %#v, want its one attempt sent to s1", settled)
			}
			if sends := state.sent(); len(sends) != 1 || sends[0].session != "s1" {
				t.Fatalf("the listener took sends %#v, want the mention's one, to s1", sends)
			}
			if publishedToSession(t, deps, issue.Key, created.ID, "s1") {
				t.Fatalf("an event of comment %s was published to %s as well as the mention's send: s1 got two copies",
					created.ID, contracts.LegacyAgentSubject("s1"))
			}
		})
	}
}

// A mention whose send fails, to a session no copy of the comment reaches - a reply in a thread a
// person started, on an issue with no route - adds no copy: the comment's comment.created payload
// is unchanged, and once the outbox has looked at it again it still reached no topic of s2's.
//
// The mention's intent is a destination of that event (D4), so the event waits behind it: it is
// unpublished while the send is held, and published once the relay has settled the mention
// failed. The payload the write committed is read from the unpublished row, and the published row
// is read after.
func TestAFailedMentionOfASessionNothingSkippedLeavesTheCommentCreatedEventAlone(t *testing.T) {
	t.Parallel()
	listener, state := newMentionListener(t)
	_ = state.hold("s2")
	handler, database, _ := newTestServer(t, testServerOptions{envoyURL: listener.URL, envoyTimeout: time.Second, clock: clock.Real(), relay: true})
	issue := createInteractionIssue(t, handler, "TEST", "A failed mention", "before")
	root := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{"body": "Where should this go?"}))
	created := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Are you there?", "reply_to": root.ID, "mentions": []map[string]any{{"target": "session:s2"}},
	}))
	if session := state.awaitSend(t); session != "s2" {
		t.Fatalf("the mention's send went to %s, want s2", session)
	}
	before := commentCreatedRow(t, database, created.ID)
	if before.publishedAt != nil {
		t.Fatalf("comment.created of %s is published while its mention's intent is still pending", created.ID)
	}

	relayOutOfItsRetries(t, database, created.ID)
	settled := settledCommentDeliveries(t, database, created.ID)
	if len(settled) != 1 || settled[0].State != "failed" {
		t.Fatalf("the mention whose send never answered = %#v, want its one attempt failed", settled)
	}
	published := eventDeliveries(t, database, "comment.created", created.ID)
	if len(published) != 1 || slices.Contains(published[0].Destinations, contracts.LegacyAgentSubject("s2")) {
		t.Fatalf("comment.created deliveries after the mention failed = %#v, want the one event's, none of it to s2", published)
	}
	if after := commentCreatedRow(t, database, created.ID); after.payload != before.payload || after.publishedAt == nil {
		t.Fatalf("comment.created after the mention failed = %+v, want its payload as the write left it and published: %+v", after, before)
	}
}

type commentCreatedState struct {
	payload     string
	publishedAt *time.Time
}

func commentCreatedRow(t *testing.T, database *store.Store, commentID string) commentCreatedState {
	t.Helper()
	var row commentCreatedState
	if err := database.Pool.QueryRow(context.Background(), `
		select payload::text, published_at from events where type = 'comment.created' and payload->>'id' = $1
	`, commentID).Scan(&row.payload, &row.publishedAt); err != nil {
		t.Fatalf("read comment.created of %s: %v", commentID, err)
	}
	return row
}

type claimedRole struct{}

func (claimedRole) RoleClaim(context.Context, string) (envoystore.RoleClaim, error) {
	return envoystore.RoleClaim{HolderSessionID: "role-holder"}, nil
}

func (claimedRole) ReleaseExpiredRoleClaim(context.Context, string, string, time.Duration) (envoystore.ExpiredRoleClaimRelease, error) {
	return envoystore.ExpiredRoleClaimSuperseded, nil
}

// Holder, EntryState and LastSeen are roles.SessionLookup: the holder is always a session that
// registered just now, so every role route this fixture resolves reaches a live holder.
func (claimedRole) Holder(context.Context, string) (session.SessionEntry, error) {
	return session.SessionEntry{SelfSubscribed: true, UpdatedAt: time.Now().UnixMilli()}, nil
}

func (claimedRole) EntryState(entry session.SessionEntry) session.State {
	return session.StateOf(entry, time.Now(), session.LiveWindow, session.GoneHorizon)
}

func (claimedRole) LastSeen(string) int64 { return time.Now().UnixMilli() }

func (claimedRole) TTL() time.Duration { return 5 * time.Minute }

func runOutboxUntilSettled(t *testing.T, deps Deps, publisher outbox.Publisher, issueKey string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		outbox.New(outbox.Deps{
			Store: deps.Store, Publisher: publisher, Broker: deps.Events,
			Listen:     deps.Store.Pool.Listener,
			Intents:    relayOf(deps),
			RoleClaims: claimedRole{}, Sessions: claimedRole{},
		}).Run(ctx)
	}()
	defer func() {
		cancel()
		<-stopped
	}()
	testwait.Until(t, "the outbox to publish every event of "+issueKey+" (unpublished)", func() (int, bool) {
		var unpublished int
		if err := deps.Store.Pool.QueryRow(context.Background(), `
			select count(*) from events where issue_key = $1 and published_at is null
		`, issueKey).Scan(&unpublished); err != nil {
			t.Fatalf("count the outbox's work on %s: %v", issueKey, err)
		}
		return unpublished, unpublished == 0
	})
}

func awaitPublishedCommentCreated(t *testing.T, database *store.Store, commentID string) {
	t.Helper()
	testwait.Until(t, "the outbox to publish the comment.created of "+commentID, func() (bool, bool) {
		var published bool
		if err := database.Pool.QueryRow(context.Background(), `
			select published_at is not null from events where type = 'comment.created' and payload->>'id' = $1
		`, commentID).Scan(&published); err != nil {
			t.Fatalf("read comment.created of %s: %v", commentID, err)
		}
		return published, published
	})
}

type recordingOutboxPublisher struct {
	bustest.NoBatches
	mu    sync.Mutex
	items []contracts.Envelope
}

func (p *recordingOutboxPublisher) Connected() bool { return true }

func (p *recordingOutboxPublisher) ConnectionChanged() <-chan struct{} { return nil }

func (p *recordingOutboxPublisher) WindowUntil(func() time.Time) bus.Sender { return p }

func (p *recordingOutboxPublisher) Request(_ string, item contracts.Envelope, _ bus.RequestOptions) <-chan error {
	return p.PublishAsync(item)
}

func (p *recordingOutboxPublisher) Probe(time.Duration) error { return nil }

// PublishStoredAsync records the copy the outbox keeps on a role's kept lane as a published one:
// the envelope's topic is the role's there too, so a keep shows as that role's topic. These
// tests' roles are all held (claimedRole), so no copy of theirs is kept.
func (p *recordingOutboxPublisher) PublishStoredAsync(_ string, item contracts.Envelope, _ string) <-chan error {
	return p.PublishAsync(item)
}

func (p *recordingOutboxPublisher) PublishAsync(item contracts.Envelope) <-chan error {
	p.mu.Lock()
	p.items = append(p.items, item)
	p.mu.Unlock()
	accepted := make(chan error, 1)
	accepted <- nil
	return accepted
}

func (p *recordingOutboxPublisher) topicsAbout(t *testing.T, commentID string) []string {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	var topics []string
	for _, item := range p.items {
		var event struct {
			Payload struct {
				ID        string `json:"id"`
				CommentID string `json:"comment_id"`
			} `json:"payload"`
		}
		if err := json.Unmarshal([]byte(item.Payload), &event); err != nil {
			t.Fatalf("decode the envelope published to %s: %v", item.Topic, err)
		}
		if event.Payload.ID == commentID || event.Payload.CommentID == commentID {
			topics = append(topics, item.Topic)
		}
	}
	return topics
}

// A mentioned session whose mention failed was left by the outbox's publish of the comment to the
// route it read then. Once the issue's route has moved, a person's Retry of that mention that
// fails too reaches no new destination: the outbox publishes nothing of the comment to the new
// route, and the comment.created row keeps the publication its first publish recorded.
func TestAFailedRetryOfAMentionSendsTheCommentToNoNewDestination(t *testing.T) {
	t.Parallel()
	listener, state := newMentionListener(t)
	_ = state.hold("s2")
	handler, database, deps := newTestServer(t, testServerOptions{envoyURL: listener.URL, envoyTimeout: time.Second})
	issue := createInteractionIssue(t, handler, "TEST", "A moved route", "before")
	route := func(to string) {
		t.Helper()
		if patched := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{
			"route": to,
		}, "alice"); patched.Code != http.StatusOK {
			t.Fatalf("route the issue to %s: status=%d body=%s", to, patched.Code, patched.Body.String())
		}
	}
	route("role:planner")
	root := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{"body": "Where should this go?"}))
	created := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Are you there?", "reply_to": root.ID, "mentions": []map[string]any{{"target": "session:s2"}},
	}))
	relayOutOfItsRetries(t, database, created.ID)
	if settled := settledCommentDeliveries(t, database, created.ID); len(settled) != 1 || settled[0].State != "failed" {
		t.Fatalf("the mention whose send never answered = %#v, want its one attempt failed", settled)
	}
	published := eventDeliveries(t, database, "comment.created", created.ID)
	if len(published) != 1 || !slices.Contains(published[0].Destinations, contracts.RoleTopicPrefix+"planner") {
		t.Fatalf("comment.created deliveries = %#v, want the one event's, the planner route among them", published)
	}
	before := commentCreatedRow(t, database, created.ID)

	route("role:implementer")
	retry := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+created.ID+"/deliveries", map[string]any{
		"delivery": "steer",
	}, "alice")
	if retry.Code != http.StatusCreated {
		t.Fatalf("retry the mention: status=%d body=%s", retry.Code, retry.Body.String())
	}
	relayOutOfItsRetries(t, database, created.ID)
	retried := settledCommentDeliveries(t, database, created.ID)
	if len(retried) != 2 || retried[1].Attempt != 2 || retried[1].State != "failed" {
		t.Fatalf("the retried mention = %#v, want its second attempt failed", retried)
	}

	publisher := &recordingOutboxPublisher{}
	runOutboxUntilSettled(t, deps, publisher, issue.Key)
	if topics := publisher.topicsAbout(t, created.ID); slices.Contains(topics, contracts.RoleTopicPrefix+"implementer") {
		t.Fatalf("the outbox published %#v about the comment once its retry failed, want nothing to the new route", topics)
	}
	after := commentCreatedRow(t, database, created.ID)
	if after.publishedAt == nil || !after.publishedAt.Equal(*before.publishedAt) || after.payload != before.payload {
		t.Fatalf("comment.created after the failed retry = %+v, want it as its first publish left it: %+v", after, before)
	}
	again := eventDeliveries(t, database, "comment.created", created.ID)
	if len(again) != 1 || !slices.Equal(again[0].Destinations, published[0].Destinations) {
		t.Fatalf("comment.created deliveries after the failed retry = %#v, want them as they were: %#v", again, published)
	}
}
