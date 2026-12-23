package main

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// This file is the listener's half of the checks that a role message Dispatch's outbox could not
// deliver reaches the role's next holder: the listener's drain, which reads a kept lane by stream
// sequence and not by who wrote it, hands the copy Dispatch's outbox kept to the session that
// claims the role afterwards. Dispatch's half of each is the test of the same name in
// internal/dispatch/outbox, which has the outbox keep the copy over one real NATS and one real
// Postgres and writes it into dispatchKeptCopiesFile; this half puts that copy on the lane as the
// outbox keeps it (keepAsTheOutbox).

// dispatchKeptCopiesFile holds, by the name of the test of internal/dispatch/outbox that kept
// them, the copies Dispatch's outbox kept on a role's kept lane, and the keys of the mentions they
// repeat. That test fails once the outbox keeps otherwise, so the tests here hand over the copies
// Dispatch keeps now.
const dispatchKeptCopiesFile = "testdata/dispatch-kept-copies.json"

type dispatchKeptCopies struct {
	Copies []contracts.Envelope `json:"copies"`
	Keys   map[string]string    `json:"keys"`
}

var readDispatchKeptCopies = sync.OnceValues(func() (map[string]dispatchKeptCopies, error) {
	var kept map[string]dispatchKeptCopies
	data, err := os.ReadFile(dispatchKeptCopiesFile)
	if err != nil {
		return nil, err
	}
	return kept, json.Unmarshal(data, &kept)
})

// dispatchKeptCopiesOf is the entry of dispatchKeptCopiesFile of t's test, holding count copies.
func dispatchKeptCopiesOf(t *testing.T, count int) dispatchKeptCopies {
	t.Helper()
	all, err := readDispatchKeptCopies()
	if err != nil {
		t.Fatalf("read %s: %v", dispatchKeptCopiesFile, err)
	}
	name := strings.SplitN(t.Name(), "/", 2)[0]
	kept, ok := all[name]
	if !ok || len(kept.Copies) != count {
		t.Fatalf("%s holds %+v under %s, want %d copies", dispatchKeptCopiesFile, kept, name, count)
	}
	return kept
}

// keepAsTheOutbox stores item on role's kept lane as Dispatch's outbox keeps a copy: one stored
// publish on the lane under the keep's own Nats-Msg-Id (bus.KeptAttemptMsgID of its first attempt,
// outbox roleForward.keep).
func keepAsTheOutbox(t *testing.T, client *bus.Client, role string, item contracts.Envelope) {
	t.Helper()
	// The keep's window is the shared wait's give-up, the bound every wait of the test keeps to;
	// a run with no deadline of its own takes the outbox's own window for one publish.
	giveUp, bounded := testwait.GiveUpAt(t)
	if !bounded {
		giveUp = time.Now().Add(contracts.ListenerCallTimeout)
	}
	stored := client.WindowUntil(func() time.Time { return giveUp }).PublishStoredAsync(bus.KeptRoleSubject(role), item, bus.KeptAttemptMsgID(item.DedupeKey, role, 1))
	if err := testwait.Receive(t, "the stream to store the outbox's copy on role "+role+"'s kept lane", stored); err != nil {
		t.Fatalf("keep %s on role %s's kept lane as the outbox does: %v", item.EventID, role, err)
	}
}

// An event Dispatch routes to a role no session holds reaches the role's next holder, once: the
// copy the outbox kept on that role's kept lane, on its own role topic, is handed by the claim that
// follows to the claimant, which is the one path such an event has to a session.
func TestAnEventDispatchRoutedToAnUnheldRoleReachesTheRolesNextHolder(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const (
		role   = "kept-from-the-outbox"
		holder = "ses_kept_from_the_outbox"
	)
	lane := newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })
	item := dispatchKeptCopiesOf(t, 1).Copies[0]
	keepAsTheOutbox(t, harness.client, role, item)
	kept := waitForKeptRoleMessage(t, harness.client, role, item.EventID)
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
	// The lane is walked again, for the same holder, so a copy handed over twice would show here:
	// the cursor the first walk wrote is what keeps the handover to exactly one.
	if err := drainKeptRole(context.Background(), *lane.deps.delivery, role, time.Now); err != nil {
		t.Fatalf("walk role %s's kept lane again: %v", role, err)
	}
	if keys := lane.keys(); len(keys) != 1 {
		t.Fatalf("the drain forwarded %d copies, want the one Dispatch kept: %v", len(keys), keys)
	}
}

// A copy Dispatch held for a role route, whose mention of a session failed, reaches that very
// session through the listener's drain under the mention's own key, with no role forward's prefix.
// The outbox kept it on the role's kept lane under the key of the failed mention of the session the
// route resolved to (Dispatch's half of this test); the session that claims the role next is that
// same session, and the host it runs on claimed that key when the mention's send landed before the
// attempt failed. So the drain forwards the copy to it as the outbox's own forward would have done,
// under that key alone (contracts.RoleForwardDedupeKey, roleForward.forwarded): the host drops it
// and the session is shown the comment once, where the prefix - a key no host has seen - would show
// it the comment a second time.
//
// The forward's Nats-Msg-Id is what makes the two writers' copies one at the stream: Dispatch's
// outbox forwards a kept copy of its own behind a keep (handOverKept) and keys it by the same rule,
// so both name the copy bus.ForwardMsgID of that key and the holder's agent subject, and the stream
// stores one copy of it for that holder however often it is forwarded.
//
// TestAnEventDispatchRoutedToAnUnheldRoleReachesTheRolesNextHolder is the other side of the rule:
// a copy whose key names no session keeps the prefix, whoever its next holder is.
func TestAKeptCopyOfAFailedMentionReachesThatSessionUnderTheMentionsKey(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const (
		role   = "kept-for-the-mentioned-session"
		holder = "ses_mentioned_by_the_held_comment"
	)
	roleTopic := contracts.RoleTopicPrefix + role
	lane := newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })
	kept := dispatchKeptCopiesOf(t, 1)
	item, mentionKey := kept.Copies[0], kept.Keys["mention"]
	if item.DedupeKey != mentionKey || item.Topic != roleTopic || !strings.Contains(mentionKey, holder) {
		t.Fatalf("%s holds a copy %q on %q and the mention key %q, want the copy of %s's failed mention on the role topic", dispatchKeptCopiesFile, item.DedupeKey, item.Topic, mentionKey, holder)
	}
	keepAsTheOutbox(t, harness.client, role, item)
	waitForKeptRoleMessage(t, harness.client, role, item.EventID)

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

// takenForwards subscribes to sessionID's agent subject as a self-subscribed session does and
// reports each envelope that arrives there. It answers nothing, as no session does: a forward is
// published into the stream for the holder's consumer, and the sender reads the server's
// acknowledgement of that publish and no answer of the session's.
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

// The listener's drain of a lane holding a copy Dispatch's outbox kept writes, once it has handed
// that copy over, the cursor Dispatch's outbox reads (bus.KeptRoleCursor,
// bus.Client.ReadKeptRoleCursor): at that copy's stream sequence, with no claim under way. That is
// the cursor Dispatch's half of this test writes for the first copy its outbox kept, whose own
// handover then finds the copy it keeps next to be the first past it and forwards it. A claim made
// on the buckets alone, as one that lands under the outbox's second keep is, starts no drain of
// this listener's: the second copy the outbox kept is left to the outbox's handover, so the
// listener's drain has forwarded the first copy alone.
func TestTheOutboxHandsACopyOverPastTheCursorTheListenersDrainWrote(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const (
		role   = "kept-past-the-drains-cursor"
		holder = "ses_past_the_drains_cursor"
	)
	ctx := context.Background()
	lane := newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })
	kept := dispatchKeptCopiesOf(t, 2)
	first, second := kept.Copies[0], kept.Copies[1]

	keepAsTheOutbox(t, harness.client, role, first)
	firstKept := waitForKeptRoleMessage(t, harness.client, role, first.EventID)
	stored, err := harness.client.NextStoredMessage(ctx, bus.KeptRoleSubject(role), 1)
	if err != nil {
		t.Fatalf("read the first copy on role %s's kept lane: %v", role, err)
	}
	lane.register(t, holder)
	lane.claim(t, holder, role)
	lane.await(t, 1)
	// The drain's write past the first copy is not the end of that claim's handover: its walk
	// reads the role's claim again before it reads on, and a handover that found the claim
	// released walks the lane again for the holder it then resolves (handOverKeptRole,
	// roleKeepHolderMoved). So the cursor is read once that handover is over.
	awaitKeptHandoversIdle(t, lane.deps.delivery, role)
	drained := testwait.Until(t, "the listener's drain to write role "+role+"'s cursor", func() (bus.StoredKeptRoleCursor, bool) {
		drained, err := harness.client.ReadKeptRoleCursor(ctx, role)
		if err != nil {
			t.Fatalf("read role %s's drain cursor: %v", role, err)
		}
		return drained, drained.Cursor.Kept > 0 && drained.Cursor.Claiming == 0
	})
	if drained.Cursor.Kept != stored.Sequence {
		t.Fatalf("role %s's drain cursor is %+v, want it at the first copy's sequence %d, where Dispatch's outbox reads its handover from", role, drained, stored.Sequence)
	}

	// The second copy the outbox kept, with the role claimed again on the buckets alone.
	keepAsTheOutbox(t, harness.client, role, second)
	waitForKeptRoleMessage(t, harness.client, role, second.EventID)
	if _, _, err := harness.registry.SetRole(holder, "test-machine", role, false); err != nil {
		t.Fatalf("claim %s for %s on the buckets: %v", role, holder, err)
	}
	awaitKeptHandoversIdle(t, lane.deps.delivery, role)
	if keys := lane.keys(); len(keys) != 1 || keys[0] != roleForwardDedupePrefix+firstKept.DedupeKey {
		t.Fatalf("the listener's drain forwarded %v, want the first copy alone: a claim on the buckets starts no drain, so the second is the outbox's handover's", keys)
	}
}
