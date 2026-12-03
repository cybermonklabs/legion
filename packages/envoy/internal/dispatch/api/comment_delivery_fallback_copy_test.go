package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
			handler, database, deps := newTestServer(t, testServerOptions{envoyURL: listener.URL, envoyTimeout: time.Second})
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
	// Never released: the send to s2 waits until its caller gives up, and the attempt fails.
	_ = state.hold("s2")
	handler, database, _ := newTestServer(t, testServerOptions{envoyURL: listener.URL, envoyTimeout: time.Second})
	issue := createInteractionIssue(t, handler, "TEST", "A failed mention", "before")
	root := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{"body": "Where should this go?"}))
	created := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Are you there?", "reply_to": root.ID, "mentions": []map[string]any{{"target": "session:s2"}},
	}))
	if session := state.awaitSend(t); session != "s2" {
		t.Fatalf("the mention's send went to %s, want s2", session)
	}
	// The send is still held, so its intent is pending and the event behind it unpublished.
	before := commentCreatedRow(t, database, created.ID)
	if before.publishedAt != nil {
		t.Fatalf("comment.created of %s is published while its mention's intent is still pending", created.ID)
	}

	// A send the stand-in never answers is a transport failure, which the relay tries again for a
	// day before it records the attempt failed, so the test runs that day out (the plan's outcome
	// table, dispatch://INFRA-7343).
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

// commentCreatedState is a comment.created row's payload, as text, and its published_at.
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

// publishedFallbackCopies runs the outbox until every event of issueKey is published and every
// copy of commentID it held back for a resent mention is settled, and returns the destinations of
// the held copies it published.
func publishedFallbackCopies(t *testing.T, deps Deps, issueKey, commentID string) []string {
	t.Helper()
	runOutboxUntilSettled(t, deps, acceptingPublisher{}, issueKey, commentID)
	rows, err := deps.Store.Pool.Query(context.Background(), `
		select destination from comment_fallback_copies where comment_id = $1 and published order by destination
	`, commentID)
	if err != nil {
		t.Fatalf("read the published fallback copies of %s: %v", commentID, err)
	}
	copies, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("decode the published fallback copies of %s: %v", commentID, err)
	}
	return copies
}

// claimedRole is the role reader runOutboxUntilSettled resolves a role route through: every role
// is claimed by one live, self-subscribed session, so the outbox forwards a role route to that
// holder with a Request the publisher records, the envelope's topic still the role's
// (outbox's roleForward). A route the outbox must not publish the comment to is then visible as
// that topic; an outbox with no reader at all would leave every role route pending, and a routed
// event unpublished.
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

// runOutboxUntilSettled runs the outbox through publisher until every event of issueKey is
// published and every copy of commentID it held back for a resent mention is settled. Its one
// bound is the test binary's deadline (testwait.Until).
func runOutboxUntilSettled(t *testing.T, deps Deps, publisher outbox.Publisher, issueKey, commentID string) {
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
	awaitOutboxSettled(t, deps.Store, issueKey, commentID)
}

// awaitOutboxSettled waits until the outbox running beside the test has published every event of
// issueKey and settled every copy of commentID it held back for a mention. Its one bound is the
// test binary's deadline (testwait.Until).
func awaitOutboxSettled(t *testing.T, database *store.Store, issueKey, commentID string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the outbox to publish every event of %s and settle every copy of %s (unpublished, unsettled)", issueKey, commentID), func() ([2]int, bool) {
		var unpublished, unsettled int
		if err := database.Pool.QueryRow(context.Background(), `
			select (select count(*) from events where issue_key = $1 and published_at is null),
			       (select count(*) from comment_fallback_copies where comment_id = $2 and settled_at is null)
		`, issueKey, commentID).Scan(&unpublished, &unsettled); err != nil {
			t.Fatalf("count the outbox's work on %s: %v", issueKey, err)
		}
		return [2]int{unpublished, unsettled}, unpublished == 0 && unsettled == 0
	})
}

// recordingOutboxPublisher takes every envelope the outbox publishes and records it, a role
// route's forward to its holder (outbox's roleForward.send) as any other: the envelope's topic is
// still the role's, so a copy the outbox sent to a role route shows as that role's topic.
type recordingOutboxPublisher struct {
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

// topicsAbout returns, in the order they were published, the topics of the envelopes whose event
// is about commentID (its comment.created, a comment.delivery, any other).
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
	// Never released: every send to s2 waits until its caller gives up, and its attempt fails.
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
	// A reply in a thread a person started: no route but the issue's reaches s2.
	root := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{"body": "Where should this go?"}))
	created := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Are you there?", "reply_to": root.ID, "mentions": []map[string]any{{"target": "session:s2"}},
	}))
	// The relay tries a send the stand-in never answers again for a day; the test runs that day
	// out (dispatch://INFRA-7343's outcome table).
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
	// The Retry's answer carries the attempt as it stood when the request's wait for the relay's
	// outcome ended: the send to s2 is held, so the relay has not settled it by then. It tries it
	// again for a day as it tried the first, which the test runs out again.
	relayOutOfItsRetries(t, database, created.ID)
	retried := settledCommentDeliveries(t, database, created.ID)
	if len(retried) != 2 || retried[1].Attempt != 2 || retried[1].State != "failed" {
		t.Fatalf("the retried mention = %#v, want its second attempt failed", retried)
	}

	publisher := &recordingOutboxPublisher{}
	runOutboxUntilSettled(t, deps, publisher, issue.Key, created.ID)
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

// heldCopy is one comment_fallback_copies row a test reads: where it would go, whether a pass has
// settled it and whether that pass published it.
type heldCopy struct {
	destination string
	settled     bool
	published   bool
}

// fallbackCopiesOf is every fallback row the outbox holds for the comment, by destination.
func fallbackCopiesOf(t *testing.T, database *store.Store, commentID string) []heldCopy {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select destination, settled_at is not null, published from comment_fallback_copies
		where comment_id = $1 order by destination
	`, commentID)
	if err != nil {
		t.Fatalf("read the fallback copies of %s: %v", commentID, err)
	}
	copies, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (heldCopy, error) {
		var held heldCopy
		return held, row.Scan(&held.destination, &held.settled, &held.published)
	})
	if err != nil {
		t.Fatalf("decode the fallback copies of %s: %v", commentID, err)
	}
	return copies
}

// awaitFallbackCopies waits until the comment has a fallback row for every destination in want
// and each of them reads settled, and answers the rows then. want is the copies the outbox is to
// hold; settled says whether to wait for a pass to decide them. Its one bound is the test
// binary's deadline (testwait.Until).
func awaitFallbackCopies(
	t *testing.T, database *store.Store, commentID string, want []string, settled bool,
) []heldCopy {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("the fallback copies of %s to be one per %v, settled=%v", commentID, want, settled), func() ([]heldCopy, bool) {
		copies := fallbackCopiesOf(t, database, commentID)
		destinations := make([]string, 0, len(copies))
		decided := true
		for _, row := range copies {
			destinations = append(destinations, row.destination)
			decided = decided && row.settled == settled
		}
		return copies, slices.Equal(destinations, want) && decided
	})
}

// awaitPublishedCommentCreated waits until the outbox has published the comment.created event of
// commentID, and answers the destinations it reached. Its one bound is the test binary's deadline
// (testwait.Until).
func awaitPublishedCommentCreated(t *testing.T, database *store.Store, commentID string) []string {
	t.Helper()
	return testwait.Until(t, "the outbox to publish the comment.created of "+commentID+" (the destinations it reached)", func() ([]string, bool) {
		var destinations []string
		var publishedAt *time.Time
		if err := database.Pool.QueryRow(context.Background(), `
			select published_at, published_destinations from events
			where type = 'comment.created' and payload->>'id' = $1
		`, commentID).Scan(&publishedAt, &destinations); err != nil {
			t.Fatalf("read comment.created of %s: %v", commentID, err)
		}
		return destinations, publishedAt != nil
	})
}

// asAnOlderSendersQueuedAttempts makes every pending attempt of the comment one an older build's
// sender still holds: the delivery intents its write committed are dropped, the claim that write
// took is renewed, and the attempts are moved back past the lease the outbox waits a send out for
// (model.DeliveryClaimLapse). That is the one state in which the outbox holds a session's copy as
// a comment_fallback_copies row (model.MentionResumedSQL): an event whose comment has delivery
// intents writes no such row at all, its copies waiting on the intent's chain instead (D4), and
// an attempt no claim holds would be adopted by the intent pass and relayed (W6). The claim is
// the one a sender writes again every mentionClaimRefresh while its lane is held
// (dispatch://INFRA-7343).
func asAnOlderSendersQueuedAttempts(t *testing.T, database *store.Store, commentID string) {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		delete from delivery_intents where post_kind = 'comment' and post_id = $1
	`, commentID); err != nil {
		t.Fatalf("drop the delivery intents of comment %s: %v", commentID, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		update comment_deliveries
		set claimed_at = now(), created_at = now() - make_interval(secs => $2)
		where comment_id = $1 and state = 'pending'
	`, commentID, (2 * model.DeliveryClaimLapse).Seconds()); err != nil {
		t.Fatalf("queue comment %s's attempts on an older sender's lane: %v", commentID, err)
	}
}

// A copy the outbox holds back for a mention whose send it waits for is the comment as written,
// kept to publish should that mention fail. The author's delete of the comment before the
// fallback pass decides the copy settles it with nothing published: the text it carries is
// withdrawn, and the session is told of the comment.deleted event instead. The delete also fails
// the mention it waited on (queueDeletedPostSettlement), which is the very state in which a pass
// publishes a held copy, so a pass that runs after the delete with the copy due publishes nothing
// of the comment to s1's own topic.
//
// The comment is one an older build's sender holds: this build's writes commit a delivery intent
// with each attempt, and an event that has intents is held back by no fallback row at all (D4),
// so the row this rule is about is written for an older build's comment alone
// (asAnOlderSendersQueuedAttempts, dispatch://INFRA-7343). The server's own relay is out
// (noRelay) until that seed is in place; the outbox the test then runs beside it publishes the
// comment.created event and holds s1's copy, the issue being routed to s1.
func TestADeleteSettlesAHeldCopyOfTheCommentWithNothingPublished(t *testing.T) {
	t.Parallel()
	listener, _ := newMentionListener(t)
	published := &recordingOutboxPublisher{}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
		envoyURL: listener.URL, envoyTimeout: pastTheRun, noRelay: true,
	})
	issue := createInteractionIssue(t, handler, "TEST", "A held copy", "before")
	if patched := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{
		"route": "session:s1",
	}, "alice"); patched.Code != http.StatusOK {
		t.Fatalf("set the route: status=%d body=%s", patched.Code, patched.Body.String())
	}
	comment := postMentionOfS1(t, handler, issue.Key, "the held one")
	asAnOlderSendersQueuedAttempts(t, database, comment)
	runRelayBesideThrough(t, served, published)
	ownTopic := contracts.LegacyAgentSubject("s1")
	awaitPublishedCommentCreated(t, database, comment)
	awaitFallbackCopies(t, database, comment, []string{ownTopic}, false)

	deleteThreadComment(t, handler, comment, "alice")
	if copies := fallbackCopiesOf(t, database, comment); len(copies) != 1 || !copies[0].settled || copies[0].published {
		t.Errorf("the held copy after the delete = %#v, want it settled with nothing published", copies)
	}
	if _, err := database.Pool.Exec(context.Background(), `
		update comment_fallback_copies set next_attempt_at = now() - interval '1 second' where comment_id = $1
	`, comment); err != nil {
		t.Fatalf("make the held copy due: %v", err)
	}
	awaitOutboxSettled(t, database, issue.Key, comment)
	if copies := fallbackCopiesOf(t, database, comment); len(copies) != 1 || copies[0].published {
		t.Errorf("the held copy once the outbox has run = %#v, want it never published", copies)
	}
	published.mu.Lock()
	defer published.mu.Unlock()
	var toS1 []string
	for _, item := range published.items {
		var event struct {
			Type    string `json:"type"`
			Payload struct {
				ID string `json:"id"`
			} `json:"payload"`
		}
		if err := json.Unmarshal([]byte(item.Payload), &event); err != nil {
			t.Fatalf("decode the envelope published to %s: %v", item.Topic, err)
		}
		if item.Topic == ownTopic && event.Payload.ID == comment {
			toS1 = append(toS1, event.Type)
		}
	}
	if slices.Contains(toS1, "comment.created") || !slices.Contains(toS1, "comment.deleted") {
		t.Errorf("the outbox published %v of the deleted comment to s1's own topic, want its comment.deleted "+
			"and no comment.created", toS1)
	}
}
