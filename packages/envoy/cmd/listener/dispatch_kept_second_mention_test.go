package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	dispatchstore "github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames/subjectnamestest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
)

// outboxFailedRoleComment writes a comment that mentions each of sessions on the issue key, routed to
// role, with one failed attempt of each mention and the delivery intent of each attempt. It returns
// the comment's event and the dedupe key of each mention, in the order of sessions.
func outboxFailedRoleComment(
	t *testing.T, database *dispatchstore.Store, broker *events.Broker, key, role string, sessions ...string,
) (model.Event, []string) {
	t.Helper()
	ctx := context.Background()
	body := "@" + strings.Join(sessions, " @") + " are you there?"
	var commentID string
	if err := database.Pool.QueryRow(ctx, `
		insert into comments (issue_key, author, body)
		values ($1, '{"kind":"user","id":"alice"}', $2) returning id::text
	`, key, body).Scan(&commentID); err != nil {
		t.Fatalf("create the comment: %v", err)
	}
	var mentions []model.Mention
	var keys []string
	for _, sessionID := range sessions {
		target := "session:" + sessionID
		if _, err := database.Pool.Exec(ctx, `
			insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'steer')
		`, commentID, target); err != nil {
			t.Fatalf("create the mention of %s: %v", target, err)
		}
		if _, err := database.Pool.Exec(ctx, `
			insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, error, created_at)
			values ($1, $2, 1, 'steer', $3, 'failed',
			        'the listener did not answer within the send window', now() - interval '2 minutes')
		`, commentID, target, sessionID); err != nil {
			t.Fatalf("create the failed attempt of %s: %v", target, err)
		}
		mentions = append(mentions, model.Mention{Target: target, Delivery: "steer", SessionID: new(sessionID)})
		keys = append(keys, contracts.AgentSendDedupeKey(sessionID, model.CommentMentionIdempotencyKey(commentID, target, "steer", 1)))
	}
	event := outboxEvent(t, database, broker, model.Event{
		IssueKey: new(key), Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.CommentEventPayload{
			Comment: model.Comment{
				ID: commentID, IssueKey: new(key), Body: body, Mentions: mentions,
			},
			SuppressRoute: true, SuppressedRoute: "role:" + role, SuppressedRouteSessionID: new(sessions[0]),
		},
	})
	if _, err := database.Pool.Exec(ctx, `
		insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, event_seq,
			addressee, reason, delivery, dedupe_id, state, settled_at)
		select 'comment', comment_id, target, attempt, $2, 'issue:' || $3::text, $4,
		       session_id, 'mention', delivery, comment_id::text || ':' || target || ':' || delivery, state, now()
		from comment_deliveries where comment_id = $1
	`, commentID, event.ID, key, event.Seq); err != nil {
		t.Fatalf("give the comment its delivery intents: %v", err)
	}
	return event, keys
}

// The kept copy is a routine role copy of a person's comment, which stays routine for a holder
// its own mention key names (see TestAKeptCopyOfAFailedMentionReachesThatSessionUnderTheMentionsKey),
// so the drain's forward goes through admission and is read from the holder's stored copy.
func TestAKeptCopyReachingASecondMentionedHolderCarriesItsOwnMentionsKey(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	enableRoleFixtureAtomicPublishing(t, harness.client)
	harness.config.controllerDeliveryGate = true
	const (
		role   = "kept-for-two-mentioned-sessions"
		first  = "ses_a_mentioned_first"
		second = "ses_b_mentioned_second"
		key    = "T-1"
	)
	lane := newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })
	database := migratedDispatchDatabase(t)
	gate, reservations := keptRoleAdmission(t, harness.client, database, second)
	broker := events.NewBroker()
	outboxRoleIssue(t, database, key, role)
	takenForwards(t, harness, first)
	secondsFrames := takenForwards(t, harness, second)
	event, mentionKeys := outboxFailedRoleComment(t, database, broker, key, role, first, second)
	firstKey, secondKey := mentionKeys[0], mentionKeys[1]
	runOutbox(t, harness, database, broker)

	testwait.Eventually(t, "Dispatch's outbox to publish the comment of an unheld role", func() bool {
		return publishedEventAt(t, database, event.ID) != nil
	})
	kept := waitForKeptRoleMessage(t, harness.client, role, fmt.Sprintf("dispatch-%d", event.ID))
	if kept.Topic != subjectnamestest.RoleTopic(role) {
		t.Fatalf("the kept copy's topic is %q, want the role topic Dispatch published it on", kept.Topic)
	}

	lane.register(t, second)
	lane.claim(t, second, role)
	subject := contracts.LegacyAgentSubject(second)
	handed := awaitStoredForward(t, harness.client, subject, "the second mentioned session's broker subject to store the kept copy the drain hands over")

	if handed.stored.Subject != subject {
		t.Fatalf("the copy reached %s, want the role's next holder's subject %s", handed.stored.Subject, subject)
	}
	if handed.item.DedupeKey != secondKey {
		t.Fatalf("the copy forwarded to %s, whose own mention's send landed before its attempt failed, is keyed %q, want that mention's own key %q, which its host drops; the kept copy is stored under %q",
			second, handed.item.DedupeKey, secondKey, kept.DedupeKey)
	}
	if strings.HasPrefix(handed.item.DedupeKey, roleForwardDedupePrefix) {
		t.Fatalf("the copy forwarded to the session whose own mention it repeats carries %q, want no role forward's prefix: a key no host has claimed shows the comment a second time",
			handed.item.DedupeKey)
	}
	if want := bus.ForwardMsgID(secondKey, subject); handed.msgID != want {
		t.Fatalf("the forward was stored under %q, want %q, so that the outbox's own handover of this copy and the drain's name one message",
			handed.msgID, want)
	}
	requireOneAdmittedForward(t, harness, lane.deps.delivery, gate, role, second, handed, reservations)
	ctx := testwait.Context(t)
	testwait.Until(t, "the drain to write role "+role+"'s cursor past the copy it handed over", func() (bus.StoredKeptRoleCursor, bool) {
		drained, err := harness.client.ReadKeptRoleCursor(ctx, role)
		if err != nil {
			t.Fatalf("read role %s's drain cursor: %v", role, err)
		}
		return drained, drained.Cursor.Kept > 0 && drained.Cursor.Claiming == 0
	})
	marker := listenerTestEnvelope(subject, "second-holder-marker-"+id.New())
	if err := harness.client.Conn.Publish(subject, marshalListenerEnvelope(t, marker)); err != nil {
		t.Fatalf("publish the marker to %s: %v", subject, err)
	}
	keys := map[string]struct{}{}
	for {
		frame := testwait.Receive(t, "the marker published to "+subject+" after the drain's forward", secondsFrames)
		if frame.EventID == marker.EventID {
			break
		}
		keys[frame.DedupeKey] = struct{}{}
	}
	if _, ok := keys[firstKey]; ok || len(keys) != 1 {
		t.Fatalf("%s's host was handed the comment under %v, want its own mention's key %q alone", second, keys, secondKey)
	}
}

// TestAKeptCopyPassesItsMentionStoredLate holds a role's kept copy whose holder has the comment already,
// from a mention that the stream stored an hour after the comment was written. The mention went to the
// session itself, so nothing can have withdrawn it.
func TestAKeptCopyPassesItsMentionStoredLate(t *testing.T) {
	t.Parallel()
	rig := newHourRig(t)
	const role, holder = "kept-late-mention", "ses_kept_late_mention"
	agent := contracts.LegacyAgentSubject(holder)
	kept, next := outboxCopy(role, "", "a comment that mentions the holder"), outboxCopy(role, "", "the role's next message")
	kept.ControllerDelivery, next.ControllerDelivery = contracts.ControllerDeliveryDeliberate, contracts.ControllerDeliveryDeliberate
	mention := kept
	mention.EventID, mention.Topic, mention.DedupeKey = id.New(), agent, contracts.AgentSendDedupeKey(holder, "comment:steer")
	mention.PayloadSummary, mention.IssuedAt = "the mention", time.Now().Add(-2*lateFrameAge).UnixMilli()
	if err := rig.client().PublishStoredAs(rig.ctx, agent, mention, bus.StoredMsgID(mention)); err != nil {
		t.Fatal(err)
	}
	kept.MentionDedupeKeys = map[string]string{holder: mention.DedupeKey}
	rig.claim(rig.listeners[0], holder, role, liveRoleActEntry)
	rig.settle(role)
	rig.keep(role, kept)
	last := rig.keep(role, next)

	lane := keptLane{role: role}
	head, err := readKeptLaneHead(rig.ctx, rig.client(), lane)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := walkKeptRole(rig.ctx, rig.listeners[0].cfg, lane, holder, liveRoleActEntry, head, rig.now, reportsInline); err != nil {
		t.Errorf("the drain stopped at the comment that its holder has: %v", err)
	}
	var got []string
	for _, item := range rig.envelopesOn(agent) {
		got = append(got, item.PayloadSummary)
	}
	if want := []string{mention.PayloadSummary, next.PayloadSummary}; !slices.Equal(got, want) {
		t.Errorf("%s's subject holds %q, want %q", holder, got, want)
	}
	if copies, cursor := len(rig.laneCopies(role)), rig.cursor(role); copies != 2 || cursor.Kept != last.sequence {
		t.Errorf("the role's lane holds %d copies with its cursor at %d, want the 2 kept with the cursor at %d", copies, cursor.Kept, last.sequence)
	}
}
