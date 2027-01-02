package main

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
)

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
	)
	lane := newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })
	database := migratedDispatchDatabase(t)
	gate, reservations := keptRoleAdmission(t, harness.client, database, second)
	kept := dispatchKeptCopiesOf(t, 1)
	item, firstKey, secondKey := kept.Copies[0], kept.Keys["first"], kept.Keys["second"]
	if !strings.Contains(firstKey, first) || !strings.Contains(secondKey, second) ||
		item.MentionDedupeKeys[first] != firstKey || item.MentionDedupeKeys[second] != secondKey {
		t.Fatalf("%s holds a copy with the mention keys %v beside the keys %q and %q, want %s's and %s's own keys",
			dispatchKeptCopiesFile, item.MentionDedupeKeys, firstKey, secondKey, first, second)
	}
	takenForwards(t, harness, first)
	secondsFrames := takenForwards(t, harness, second)
	keepAsTheOutbox(t, harness.client, role, item)
	stored := waitForKeptRoleMessage(t, harness.client, role, item.EventID)
	if stored.Topic != contracts.RoleSubject(contracts.RoleProject(role), role) {
		t.Fatalf("the kept copy's topic is %q, want the role topic Dispatch published it on", stored.Topic)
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
			second, handed.item.DedupeKey, secondKey, stored.DedupeKey)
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
