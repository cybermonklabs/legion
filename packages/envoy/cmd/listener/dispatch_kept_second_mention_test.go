package main

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A comment that mentions two sessions, both of whose mentions landed and were then recorded
// failed, is kept by Dispatch's outbox for the role nobody holds under one key, and the session
// that claims the role next may be either of them. The kept copy carries the lowest session's
// failed mention (roleFallbackKey in internal/dispatch/outbox/role.go, Dispatch's half of this
// test, which writes the copy and both mentions' keys into dispatchKeptCopiesFile), so a drain that
// forwarded it to any other holder with contracts.RoleForwardDedupePrefix in front of a key that
// host never claimed would show the second mentioned session - whose own mention's send landed -
// the comment twice.
//
// That is the defect TestAKeptCopyOfAFailedMentionReachesThatSessionUnderTheMentionsKey holds
// shut for one mentioned session, one door further out: what the holder's host has already seen
// is decided by which session claims the role, which no writer of the lane knows when the copy
// is kept. The copy a holder is handed must therefore carry the key of that holder's own failed
// mention, whichever of the comment's mentioned sessions claims the role.
//
// Measured on the real binaries at 5684c712 (two-mention kept-copy scenario, the comment's
// mentions of ses-a and ses-r both failed on a receipt timeout and ses-r claiming the role
// afterwards): ses-r was shown each of 4 comments twice, under
// agent.ses-r.<comment>:session:ses-r:steer and
// envoy.role.forward.agent.ses-a.<comment>:session:ses-a:steer.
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
	if !strings.Contains(firstKey, first) || !strings.Contains(secondKey, second) || item.DedupeKey != firstKey {
		t.Fatalf("%s holds the copy %q and the keys %q and %q, want the copy under %s's mention's key beside %s's",
			dispatchKeptCopiesFile, item.DedupeKey, firstKey, secondKey, first, second)
	}
	takenForwards(t, harness, first)
	secondsFrames := takenForwards(t, harness, second)
	keepAsTheOutbox(t, harness.client, role, item)
	stored := waitForKeptRoleMessage(t, harness.client, role, item.EventID)
	if stored.Topic != contracts.RoleTopicPrefix+role {
		t.Fatalf("the kept copy's topic is %q, want the role topic Dispatch published it on", stored.Topic)
	}

	// The second mentioned session, not the first, is the one that claims the role.
	lane.register(t, second)
	lane.claim(t, second, role)
	handed := lane.await(t, 1)

	if handed[0].holder != second {
		t.Fatalf("the copy reached %s, want the role's next holder %s", handed[0].holder, second)
	}
	if handed[0].key != secondKey {
		t.Fatalf("the copy forwarded to %s, whose own mention's send landed before its attempt failed, is keyed %q, want that mention's own key %q, which its host drops; the kept copy carries %q, the first mentioned session's",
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
	// The whole of what that session's host is handed by the listener: this forward under its own
	// mention's key. Every writer of its agent subject here publishes on the harness's own
	// connection - the drain, whose stand-in publishes its forward before it records it
	// (newKeptLaneUnderClaim) - and the drain's walk has ended once it wrote the lane's cursor, so a
	// marker published there on that connection after it reaches the subscriber after everything
	// the drain published, and the frames read up to it are all of them (NATS keeps one
	// connection's publishes in order).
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
