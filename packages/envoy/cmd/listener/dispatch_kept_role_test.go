package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	dispatchapi "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/outbox"
	dispatchstore "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roles"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

func outboxRoleIssue(t *testing.T, database *dispatchstore.Store, key, role string) {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice') on conflict do nothing`); err != nil {
		t.Fatalf("create the project: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, route, created_by, rank)
		values ($1, 'TT', 1, 'Routed to a role nobody holds', $2, '{"kind":"user","id":"alice"}', 'U')
	`, key, "role:"+role); err != nil {
		t.Fatalf("create the issue: %v", err)
	}
}

func outboxRoleEvent(t *testing.T, database *dispatchstore.Store, broker *events.Broker, key, role string) model.Event {
	t.Helper()
	outboxRoleIssue(t, database, key, role)
	return outboxIssueEvent(t, database, broker, key, "3b2f4a6d-7c18-4a52-9e0b-1d5c7a9f2e34", "for whoever takes the role")
}

func outboxIssueEvent(t *testing.T, database *dispatchstore.Store, broker *events.Broker, key, messageID, body string) model.Event {
	t.Helper()
	return outboxEvent(t, database, broker, model.Event{
		IssueKey: new(key), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.Message{ID: messageID, IssueKey: new(key), Body: body},
	})
}

func outboxEvent(t *testing.T, database *dispatchstore.Store, broker *events.Broker, event model.Event) model.Event {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the event's transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	appended, err := broker.Append(ctx, tx, event)
	if err != nil {
		t.Fatalf("append the event: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the event: %v", err)
	}
	return appended
}

func runOutbox(t *testing.T, harness listenerDeliveryHarness, database *dispatchstore.Store, broker *events.Broker) {
	t.Helper()
	runOutboxThrough(t, harness, database, broker, harness.client, nil)
}

func runOutboxThrough(t *testing.T, harness listenerDeliveryHarness, database *dispatchstore.Store, broker *events.Broker, publisher outbox.Publisher, intents model.RelayFunc) {
	t.Helper()
	runOutboxWithRoleWake(t, harness, database, broker, publisher, intents, true)
}

func runOutboxWithRoleWake(t *testing.T, harness listenerDeliveryHarness, database *dispatchstore.Store, broker *events.Broker, publisher outbox.Publisher, intents model.RelayFunc, watch bool) {
	t.Helper()
	holders := roles.NewBuckets(harness.client, roles.Windows{Now: harness.sessionClock.Now})
	var claims roles.ClaimStore = holders
	if !watch {
		claims = struct{ roles.ClaimStore }{holders}
	}
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		outbox.New(outbox.Deps{
			Store: database, Publisher: publisher, Broker: broker, Listen: database.Pool.Listener,
			RoleClaims: claims, Sessions: holders, KeptLanes: harness.client, Intents: intents,
		}).Run(ctx)
		close(stopped)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "Dispatch's outbox to stop", stopped)
	})
}

func publishedEventAt(t *testing.T, database *dispatchstore.Store, eventID int64) *time.Time {
	t.Helper()
	var published *time.Time
	if err := database.Pool.QueryRow(context.Background(),
		`select published_at from events where id = $1`, eventID).Scan(&published); err != nil {
		t.Fatalf("read event %d: %v", eventID, err)
	}
	return published
}

func TestAnEventDispatchRoutedToAnUnheldRoleReachesTheRolesNextHolder(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const (
		role   = "kept-from-the-outbox"
		holder = "ses_kept_from_the_outbox"
		key    = "T-1"
	)
	lane := newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })
	database := migratedDispatchDatabase(t)
	broker := events.NewBroker()
	event := outboxRoleEvent(t, database, broker, key, role)
	runOutbox(t, harness, database, broker)

	testwait.Eventually(t, "Dispatch's outbox to publish the event of an unheld role", func() bool {
		return publishedEventAt(t, database, event.ID) != nil
	})
	kept := waitForKeptRoleMessage(t, harness.client, role, fmt.Sprintf("dispatch-%d", event.ID))
	if kept.Topic != contracts.RoleTopicPrefix+role {
		t.Fatalf("the kept copy's topic is %q, want the role topic Dispatch published it on", kept.Topic)
	}

	lane.register(t, holder)
	lane.claim(t, holder, role)
	handed := lane.await(t, 1)

	if handed[0].holder != holder {
		t.Fatalf("the copy reached %s, want the role's next holder %s", handed[0].holder, holder)
	}
	if want := roleForwardDedupePrefix + kept.DedupeKey; handed[0].key != want {
		t.Fatalf("the copy was forwarded under %q, want %q", handed[0].key, want)
	}
	if err := drainKeptRole(context.Background(), *lane.deps.delivery, role, time.Now); err != nil {
		t.Fatalf("walk role %s's kept lane again: %v", role, err)
	}
	if keys := lane.keys(); len(keys) != 1 {
		t.Fatalf("the drain forwarded %d copies, want the one Dispatch kept: %v", len(keys), keys)
	}
}

func TestTheControllerWhoClaimsAVacantRoleReceivesItsPendingFeed(t *testing.T) {
	t.Parallel()
	const role, holder = "legion-tt-controller", "ses_kept_feed_controller"
	const text = "Created TT-1: Routed to a role nobody holds"
	harness := newListenerDeliveryHarness(t)
	lane := newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })
	database := migratedDispatchDatabase(t)
	broker := events.NewBroker()
	outboxRoleIssue(t, database, "TT-1", role)
	event := outboxEvent(t, database, broker, model.Event{
		ProjectKey: new("TT"), Project: "TT", Type: model.ControllerFeedEventType, Actor: model.ControllerFeedActor,
		Payload: model.ControllerFeedEventPayload{
			Project: "TT",
			Write:   model.ControllerFeedWrite{EventType: "issue.created", EventID: 42, Actor: model.Actor{Kind: "user", ID: "alice"}},
			Changes: []model.ControllerFeedChange{{Kind: "created", Issue: "TT-1", Title: "Routed to a role nobody holds"}},
			Text:    text,
		},
	})
	runOutboxWithRoleWake(t, harness, database, broker, harness.client, nil, false)
	key := fmt.Sprintf("dispatch-%d", event.ID)
	testwait.Eventually(t, "Dispatch to schedule another try for the vacant role", func() bool {
		var pending bool
		if err := database.Pool.QueryRow(t.Context(), `
			select published_at is null and next_attempt_at is not null from events where id = $1
		`, event.ID).Scan(&pending); err != nil {
			t.Fatalf("read the pending controller feed: %v", err)
		}
		return pending
	})
	assertNothingKept(t, harness.client, role)

	lane.register(t, holder)
	lane.claim(t, holder, role)
	testwait.Eventually(t, "Dispatch's scheduled retry to reach the new holder without a role wake", func() bool {
		return publishedEventAt(t, database, event.ID) != nil
	})
	stored, err := harness.client.JS().GetLastMsg(bus.Stream, contracts.LegacyAgentSubject(holder))
	if err != nil {
		t.Fatalf("read the controller's copy: %v", err)
	}
	var received contracts.Envelope
	if err := json.Unmarshal(stored.Data, &received); err != nil {
		t.Fatalf("decode the controller's copy: %v", err)
	}
	var body struct {
		Type    string                           `json:"type"`
		Payload model.ControllerFeedEventPayload `json:"payload"`
	}
	if err := json.Unmarshal([]byte(received.Payload), &body); err != nil {
		t.Fatalf("decode the controller's feed event: %v", err)
	}
	if received.Topic != "notifications.role.legion-tt-controller" || received.DedupeKey != roleForwardDedupePrefix+key ||
		received.KeptAt != nil || body.Type != "controller.feed" || body.Payload.Project != "TT" || body.Payload.Text != text {
		t.Fatalf("received %+v with payload %+v, want the pending feed %s and its text", received, body, key)
	}
}

func TestAControllerRoleClaimWakesItsPendingFeedBeforeRetry(t *testing.T) {
	t.Parallel()
	testControllerClaimWakesPendingFeed(t, false)
}

func TestAReplacementControllerClaimWakesAFeedWaitingOnAnUnresponsiveHolder(t *testing.T) {
	t.Parallel()
	testControllerClaimWakesPendingFeed(t, true)
}

func testControllerClaimWakesPendingFeed(t *testing.T, replacing bool) {
	t.Helper()
	const role, holder = "legion-tt-controller", "ses_claim_wakes_feed"
	seed, public := testnats.User(t)
	grant := natsgrant.Dispatch("claim-wake-test")
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}})
	harness := newListenerDeliveryHarnessOn(t, setupPublishTestClientOn(t, server.AdminURL))
	dispatch, err := bus.Connect([]string{server.URL()}, bus.WithEnvironment(func(key string) (string, bool) {
		if key == bus.NkeySeedEnvVar {
			return seed, true
		}
		return "", false
	}))
	if err != nil {
		t.Fatalf("connect with the Dispatch grant: %v", err)
	}
	t.Cleanup(dispatch.Close)
	lane := newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })
	if replacing {
		const previous = "ses_claim_wakes_previous"
		lane.register(t, previous)
		lane.claim(t, previous, role)
		harness.sessionClock.Advance(session.LiveWindow + time.Minute)
		read := roles.NewBuckets(dispatch, roles.Windows{Now: harness.sessionClock.Now})
		if resolution, err := roles.ResolveHolder(t.Context(), read, read, role); err != nil || resolution.HolderState != session.Unresponsive {
			t.Fatalf("before appending the feed: holder state %s, error %v; want unresponsive", resolution.HolderState, err)
		}
	}
	database := migratedDispatchDatabase(t)
	broker := events.NewBroker()
	outboxRoleIssue(t, database, "TT-1", role)
	if _, err := database.Pool.Exec(t.Context(), `insert into projects (key, name, default_assignee)
		values ('OTHER', 'Other', 'alice')`); err != nil {
		t.Fatalf("create the other project: %v", err)
	}
	addFeed := func(project string) model.Event {
		t.Helper()
		return outboxEvent(t, database, broker, model.Event{
			ProjectKey: &project, Project: project, Type: model.ControllerFeedEventType, Actor: model.ControllerFeedActor,
			Payload: model.ControllerFeedEventPayload{Project: project, Text: "A feed waiting for a holder"},
		})
	}
	event, other := addFeed("TT"), addFeed("OTHER")
	dispatchHarness := harness
	dispatchHarness.client = dispatch
	runOutbox(t, dispatchHarness, database, broker)
	testwait.Eventually(t, "both feeds to wait for their project's controller", func() bool {
		var pending int
		if err := database.Pool.QueryRow(t.Context(), `
			select count(*) from events where id in ($1, $2) and published_at is null and next_attempt_at is not null
		`, event.ID, other.ID).Scan(&pending); err != nil {
			t.Fatalf("read pending feeds: %v", err)
		}
		return pending == 2
	})
	if _, err := database.Pool.Exec(t.Context(), `update events set next_attempt_at = now() + interval '1 hour'
		where id in ($1, $2)`, event.ID, other.ID); err != nil {
		t.Fatalf("keep both retries outside the test's observation window: %v", err)
	}
	if replacing {
		harness.sessionClock.Advance(session.GoneHorizon)
	}

	lane.register(t, holder)
	lane.claim(t, holder, role)
	testwait.Eventually(t, "the real role claim to deliver its feed without waiting for the retry", func() bool {
		return publishedEventAt(t, database, event.ID) != nil
	})
	var unrelatedStillWaiting bool
	if err := database.Pool.QueryRow(t.Context(), `
		select published_at is null and next_attempt_at > now() + interval '30 minutes' from events where id = $1
	`, other.ID).Scan(&unrelatedStillWaiting); err != nil || !unrelatedStillWaiting {
		t.Fatalf("other project's retry moved on this claim: waiting=%v, error=%v", unrelatedStillWaiting, err)
	}
	stored, err := harness.client.JS().GetLastMsg(bus.Stream, contracts.LegacyAgentSubject(holder))
	if err != nil {
		t.Fatalf("read the controller's copy: %v", err)
	}
	var received contracts.Envelope
	if err := json.Unmarshal(stored.Data, &received); err != nil {
		t.Fatalf("decode the controller's copy: %v", err)
	}
	if received.SourceEventID != fmt.Sprint(event.ID) {
		t.Fatalf("controller received feed %q, want %d", received.SourceEventID, event.ID)
	}
}

func outboxHeldRoleComment(t *testing.T, database *dispatchstore.Store, broker *events.Broker, key, role, sessionID string) (string, model.Event, string) {
	t.Helper()
	ctx := context.Background()
	body := "@" + sessionID + " are you there?"
	var commentID string
	if err := database.Pool.QueryRow(ctx, `
		insert into comments (issue_key, author, body)
		values ($1, '{"kind":"user","id":"alice"}', $2) returning id::text
	`, key, body).Scan(&commentID); err != nil {
		t.Fatalf("create the comment: %v", err)
	}
	target := "session:" + sessionID
	if _, err := database.Pool.Exec(ctx, `
		insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'steer')
	`, commentID, target); err != nil {
		t.Fatalf("create the mention of %s: %v", target, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, created_at, claimed_at)
		values ($1, $2, 1, 'steer', $3, 'pending', now() - interval '2 minutes', now() - interval '2 minutes')
	`, commentID, target, sessionID); err != nil {
		t.Fatalf("create the mention's attempt: %v", err)
	}
	event := outboxEvent(t, database, broker, model.Event{
		IssueKey: new(key), Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.CommentEventPayload{
			Comment: model.Comment{
				ID: commentID, IssueKey: new(key), Body: body,
				Mentions: []model.Mention{{Target: target, Delivery: "steer", SessionID: new(sessionID)}},
			},
			SuppressRoute: true, SuppressedRoute: "role:" + role, SuppressedRouteSessionID: new(sessionID),
		},
	})
	return commentID, event, contracts.AgentSendDedupeKey(sessionID, model.CommentMentionIdempotencyKey(commentID, target, "steer"))
}

func heldFallbackCopies(t *testing.T, database *dispatchstore.Store, commentID, destination string) int {
	t.Helper()
	var rows int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from comment_fallback_copies where comment_id = $1 and destination = $2
	`, commentID, destination).Scan(&rows); err != nil {
		t.Fatalf("read the comment's held copies: %v", err)
	}
	return rows
}

const outboxMentionWait = 2 * time.Second

func dueHeldCopy(t *testing.T, database *dispatchstore.Store, commentID string) {
	t.Helper()
	ctx := context.Background()
	held, err := database.Pool.Exec(ctx, `
		update comment_fallback_copies set next_attempt_at = now() - interval '1 second'
		where comment_id = $1 and settled_at is null
			and next_attempt_at > now() and next_attempt_at <= now() + make_interval(secs => $2)
	`, commentID, outboxMentionWait.Seconds())
	if err != nil {
		t.Fatalf("make the comment's held copy due: %v", err)
	}
	if held.RowsAffected() == 0 {
		return
	}
	if _, err := database.Pool.Exec(ctx, `select pg_notify($1, '')`, dispatchapi.EventsChannel); err != nil {
		t.Fatalf("wake the outbox on %s: %v", dispatchapi.EventsChannel, err)
	}
}

func TestAKeptCopyOfAFailedMentionReachesThatSessionUnderTheMentionsKey(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const (
		role   = "kept-for-the-mentioned-session"
		holder = "ses_mentioned_by_the_held_comment"
		key    = "T-1"
	)
	roleTopic := contracts.RoleTopicPrefix + role
	lane := newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })
	database := migratedDispatchDatabase(t)
	broker := events.NewBroker()
	outboxRoleIssue(t, database, key, role)
	commentID, event, mentionKey := outboxHeldRoleComment(t, database, broker, key, role, holder)
	runOutbox(t, harness, database, broker)

	testwait.Eventually(t, "Dispatch's outbox to hold the route's copy of the comment", func() bool {
		return heldFallbackCopies(t, database, commentID, roleTopic) == 1
	})
	if _, err := database.Pool.Exec(context.Background(),
		`update comment_deliveries set state = 'failed' where comment_id = $1`, commentID); err != nil {
		t.Fatalf("fail the mention's resend: %v", err)
	}
	ctx := testwait.Context(t)
	kept := testwait.Until(t, "the fallback pass to keep the held copy for the role's next holder", func() (contracts.Envelope, bool) {
		item, _, ok := readKeptRoleCopyWithin(ctx, t, harness.client, role)
		if ok && item.DedupeKey == mentionKey {
			return item, true
		}
		dueHeldCopy(t, database, commentID)
		return item, false
	})
	if kept.Topic != roleTopic || kept.EventID != fmt.Sprintf("dispatch-%d", event.ID) {
		t.Fatalf("the kept copy is event %q on topic %q, want the comment's event on the role topic Dispatch held it for",
			kept.EventID, kept.Topic)
	}

	lane.register(t, holder)
	lane.claim(t, holder, role)
	handed := lane.await(t, 1)

	if handed[0].holder != holder {
		t.Fatalf("the copy reached %s, want the mentioned session %s, which claimed the role", handed[0].holder, holder)
	}
	if handed[0].key != mentionKey {
		t.Fatalf("the copy was forwarded under %q, want the mention's own key %q, which that session's host drops",
			handed[0].key, mentionKey)
	}
	if strings.HasPrefix(handed[0].key, roleForwardDedupePrefix) {
		t.Fatalf("the copy forwarded to the session its own mention names carries %q, want no role forward's prefix",
			handed[0].key)
	}
	subject := contracts.LegacyAgentSubject(holder)
	if want := bus.ForwardMsgID(mentionKey, subject); handed[0].msgID != want {
		t.Fatalf("the forward was made under %q, want %q: the outbox's own handover of a kept copy names it that, and the stream stores the two as one",
			handed[0].msgID, want)
	}
}

type keptUnderAClaim struct {
	*bus.Client
	nth   int32
	keeps atomic.Int32
	claim func()
}

func (p *keptUnderAClaim) WindowUntil(deadline func() time.Time) bus.Sender {
	return keptUnderAClaimWindow{Sender: p.Client.WindowUntil(deadline), publisher: p}
}

type keptUnderAClaimWindow struct {
	bus.Sender
	publisher *keptUnderAClaim
}

func (w keptUnderAClaimWindow) PublishStoredAsync(subject string, item contracts.Envelope, msgID string) <-chan error {
	if w.publisher.keeps.Add(1) == w.publisher.nth {
		w.publisher.claim()
	}
	return w.Sender.PublishStoredAsync(subject, item, msgID)
}

func takenForwards(t *testing.T, harness listenerDeliveryHarness, sessionID string) <-chan contracts.Envelope {
	t.Helper()
	taken := make(chan contracts.Envelope, 16)
	sub, err := harness.client.Conn.Subscribe(contracts.LegacyAgentSubject(sessionID), func(msg *natsgo.Msg) {
		var item contracts.Envelope
		if err := json.Unmarshal(msg.Data, &item); err != nil {
			return
		}
		taken <- item
	})
	if err != nil {
		t.Fatalf("subscribe to %s's agent subject: %v", sessionID, err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := harness.client.Conn.Flush(); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}
	return taken
}

func keptRoleCopies(t *testing.T, client *bus.Client, role string) []contracts.Envelope {
	t.Helper()
	ctx := testwait.Context(t)
	var copies []contracts.Envelope
	for seq := uint64(1); ; {
		stored, err := client.NextStoredMessage(ctx, bus.KeptRoleSubject(role), seq)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			return copies
		}
		if err != nil {
			t.Fatalf("read role %s's kept lane after %d: %v", role, seq, err)
		}
		var item contracts.Envelope
		if err := json.Unmarshal(stored.Data, &item); err != nil {
			t.Fatalf("decode role %s's kept copy at %d: %v", role, stored.Sequence, err)
		}
		copies = append(copies, item)
		seq = stored.Sequence + 1
	}
}

func TestTheOutboxHandsACopyOverPastTheCursorTheListenersDrainWrote(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const (
		role   = "kept-past-the-drains-cursor"
		holder = "ses_past_the_drains_cursor"
		key    = "T-1"
	)
	lane := newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })
	taken := takenForwards(t, harness, holder)
	database := migratedDispatchDatabase(t)
	broker := events.NewBroker()
	ctx := context.Background()

	publisher := &keptUnderAClaim{Client: harness.client, nth: 2, claim: func() {
		lane.register(t, holder)
		if _, _, err := harness.registry.SetRole(holder, "test-machine", role, false); err != nil {
			t.Errorf("claim %s for %s under the keep: %v", role, holder, err)
		}
	}}

	first := outboxRoleEvent(t, database, broker, key, role)
	runOutboxThrough(t, harness, database, broker, publisher, nil)
	testwait.Eventually(t, "Dispatch's outbox to publish the first event of an unheld role", func() bool {
		return publishedEventAt(t, database, first.ID) != nil
	})
	firstKept := waitForKeptRoleMessage(t, harness.client, role, fmt.Sprintf("dispatch-%d", first.ID))
	lane.register(t, holder)
	lane.claim(t, holder, role)
	lane.await(t, 1)
	awaitKeptHandoversIdle(t, lane.deps.delivery, role)
	var drained bus.StoredKeptRoleCursor
	testwait.Eventually(t, "the listener's drain to write role "+role+"'s cursor", func() bool {
		var err error
		drained, err = harness.client.ReadKeptRoleCursor(ctx, role)
		if err != nil {
			t.Fatalf("read role %s's drain cursor: %v", role, err)
		}
		return drained.Cursor.Kept > 0 && drained.Cursor.Claiming == 0
	})

	if _, err := harness.registry.Remove(ctx, holder, []string{contracts.RoleTopicPrefix + role}, store.RoleReleaseAuthority{Force: true}, nil); err != nil {
		t.Fatalf("release %s's claim of %s: %v", holder, role, err)
	}
	second := outboxIssueEvent(t, database, broker, key, "9f2c6e18-40b7-4d35-8a91-5e07c3b8df42", "the issue's next event")

	testwait.Eventually(t, "Dispatch's outbox to publish the issue's next event", func() bool {
		return publishedEventAt(t, database, second.ID) != nil
	})
	secondKey := fmt.Sprintf("dispatch-%d", second.ID)
	var handed contracts.Envelope
	for handed.EventID != secondKey {
		handed = testwait.Receive(t, "a forward of "+secondKey+" to reach the holder on its agent subject", taken)
	}
	if handed.EventID != secondKey || handed.DedupeKey != roleForwardDedupePrefix+secondKey {
		t.Fatalf("the holder was handed event %q under dedupe key %q, want the role forward of the kept %q",
			handed.EventID, handed.DedupeKey, secondKey)
	}
	if handed.KeptAt == nil {
		t.Fatal("the copy reached the holder with no kept_at, want the time the outbox kept it")
	}
	after, err := harness.client.ReadKeptRoleCursor(ctx, role)
	if err != nil {
		t.Fatalf("read role %s's drain cursor after the handover: %v", role, err)
	}
	if after != drained {
		t.Fatalf("role %s's drain cursor is %+v after the handover, want the %+v the drain left: the cursor is the listener's to write",
			role, after, drained)
	}
	waitForKeptRoleMessage(t, harness.client, role, secondKey)
	onTheLane := keptRoleCopies(t, harness.client, role)
	if len(onTheLane) != 2 ||
		onTheLane[0].EventID != firstKept.EventID || onTheLane[0].DedupeKey != firstKept.DedupeKey || onTheLane[0].KeptAt != nil ||
		onTheLane[1].EventID != secondKey || onTheLane[1].DedupeKey != secondKey || onTheLane[1].KeptAt != nil {
		t.Fatalf("role %s's kept lane holds %+v, want the copy the drain walked (%s) and then the copy the outbox kept for %s, each as its sender sent it with no kept_at of its own",
			role, onTheLane, firstKept.EventID, secondKey)
	}
	if keys := lane.keys(); len(keys) != 1 || keys[0] != roleForwardDedupePrefix+firstKept.DedupeKey {
		t.Fatalf("the listener's drain forwarded %v, want the first copy alone: the second reached the holder from the outbox's own handover", keys)
	}
}
