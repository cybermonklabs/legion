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
	if err := drainKeptRole(context.Background(), *lane.deps.delivery, role, time.Now); err != nil {
		t.Fatalf("walk role %s's kept lane again: %v", role, err)
	}
	if keys := lane.keys(); len(keys) != 1 {
		t.Fatalf("the drain forwarded %d copies, want the one Dispatch kept: %v", len(keys), keys)
	}
}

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
