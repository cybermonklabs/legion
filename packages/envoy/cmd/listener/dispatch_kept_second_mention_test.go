package main

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAKeptCopyReachingASecondMentionedHolderCarriesItsOwnMentionsKey(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const (
		role   = "kept-for-two-mentioned-sessions"
		first  = "ses_a_mentioned_first"
		second = "ses_b_mentioned_second"
	)
	lane := newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })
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
	if stored.Topic != contracts.RoleSubject(contracts.NoProject, role) {
		t.Fatalf("the kept copy's topic is %q, want the role topic Dispatch published it on", stored.Topic)
	}

	lane.register(t, second)
	lane.claim(t, second, role)
	handed := lane.await(t, 1)

	if handed[0].holder != second {
		t.Fatalf("the copy reached %s, want the role's next holder %s", handed[0].holder, second)
	}
	if handed[0].key != secondKey {
		t.Fatalf("the copy forwarded to %s, whose own mention's send landed before its attempt failed, is keyed %q, want that mention's own key %q, which its host drops; the kept copy is stored under %q",
			second, handed[0].key, secondKey, stored.DedupeKey)
	}
	if strings.HasPrefix(handed[0].key, roleForwardDedupePrefix) {
		t.Fatalf("the copy forwarded to the session whose own mention it repeats carries %q, want no role forward's prefix: a key no host has claimed shows the comment a second time",
			handed[0].key)
	}
	if want := bus.ForwardMsgID(secondKey, contracts.LegacyAgentSubject(second)); handed[0].msgID != want {
		t.Fatalf("the forward was made under %q, want %q, so that the outbox's own handover of this copy and the drain's name one message",
			handed[0].msgID, want)
	}
	ctx := testwait.Context(t)
	testwait.Until(t, "the drain to write role "+role+"'s cursor past the copy it handed over", func() (bus.StoredKeptRoleCursor, bool) {
		drained, err := harness.client.ReadKeptRoleCursor(ctx, role)
		if err != nil {
			t.Fatalf("read role %s's drain cursor: %v", role, err)
		}
		return drained, drained.Cursor.Kept > 0 && drained.Cursor.Claiming == 0
	})
	subject := contracts.LegacyAgentSubject(second)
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
