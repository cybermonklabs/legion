package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roles"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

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

func dispatchKeptCopiesOf(t *testing.T, count int) dispatchKeptCopies {
	t.Helper()
	all, err := readDispatchKeptCopies()
	if err != nil {
		t.Fatalf("read %s: %v", dispatchKeptCopiesFile, err)
	}
	kept, ok := all[t.Name()]
	if !ok || len(kept.Copies) != count {
		t.Fatalf("%s holds %+v under %s, want %d copies", dispatchKeptCopiesFile, kept, t.Name(), count)
	}
	return kept
}

func keepAsTheOutbox(t *testing.T, client *bus.Client, role string, item contracts.Envelope) {
	t.Helper()
	giveUp, bounded := testwait.GiveUpAt(t)
	if !bounded {
		giveUp = time.Now().Add(contracts.ListenerCallTimeout)
	}
	identity := &bus.KeptCopyIdentity{Key: bus.MsgIDKey(item).String(), Role: role, Attempt: 1}
	stored := client.WindowUntil(func() time.Time { return giveUp }).PublishStoredAsync(bus.KeptRoleSubject(role), item, identity.LogicalID(), identity)
	if err := testwait.Receive(t, "the stream to store the outbox's copy on role "+role+"'s kept lane", stored); err != nil {
		t.Fatalf("keep %s on role %s's kept lane as the outbox does: %v", item.EventID, role, err)
	}
}

func TestDispatchReadsAndIsWokenByAControllerClaimMadeOnTheRoleRoute(t *testing.T) {
	t.Parallel()
	const role, holder = "legion-tt-controller", "ses_controller_now"
	for _, row := range []struct{ name, previous string }{
		{"a role nobody held", ""},
		{"a role whose holder is gone", "ses_controller_before"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			seed, public := testnats.User(t)
			grant := natsgrant.FamilyDeny(natsgrant.Dispatch("role-route-test", storeWords), natsgrant.FamilyGrantDispatch)
			server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
				Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
				Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
			}})
			harness := newListenerDeliveryHarnessOn(t, setupPublishTestClientOn(t, server.AdminURL))
			dispatch, err := bus.Connect([]string{server.URL()}, bus.WithEnvironment(testnats.SeedOnly(seed)))
			if err != nil {
				t.Fatalf("connect with Dispatch's grant: %v", err)
			}
			t.Cleanup(func() { bustest.Close(t, dispatch) })
			lane := newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })
			read := roles.NewBuckets(dispatch, roles.Windows{Now: harness.sessionClock.Now})

			ctx, stop := context.WithCancel(context.Background())
			woken, ended := make(chan string, 16), make(chan error, 1)
			go func() {
				ended <- roles.WatchControllerClaims(ctx, dispatch, func(project string) { woken <- project })
			}()
			t.Cleanup(func() {
				stop()
				if err := testwait.Receive(t, "Dispatch's watch of the controllers' claims to end", ended); !errors.Is(err, context.Canceled) {
					t.Errorf("Dispatch's watch of the controllers' claims ended with %v, want it to last until the test stops it", err)
				}
			})
			requireHolder := func(sessionID string, state session.State) {
				t.Helper()
				resolution, err := roles.ResolveHolder(testwait.Context(t), read, read, role)
				if err != nil || resolution.Holder != sessionID || resolution.HolderState != state {
					t.Fatalf("Dispatch reads %s as held by %q, %s (%v), want %s, %s", role, resolution.Holder, resolution.HolderState, err, sessionID, state)
				}
			}
			claim := func(sessionID string) {
				t.Helper()
				for len(woken) > 0 {
					<-woken
				}
				lane.register(t, sessionID)
				lane.claim(t, sessionID, role)
				if project := testwait.Receive(t, "Dispatch's watch to wake for "+sessionID+"'s claim", woken); project != "TT" {
					t.Fatalf("%s's claim woke Dispatch for project %q, want TT", sessionID, project)
				}
				requireHolder(sessionID, session.Live)
			}
			if row.previous != "" {
				claim(row.previous)
				harness.sessionClock.Advance(session.LiveWindow + time.Minute)
				requireHolder(row.previous, session.Unresponsive)
				harness.sessionClock.Advance(session.GoneHorizon)
			}
			claim(holder)
		})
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
	if kept.Topic != contracts.RoleSubject(contracts.RoleProject(role), role) {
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
	roleTopic := contracts.RoleSubject(contracts.RoleProject(role), role)
	lane := newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })
	kept := dispatchKeptCopiesOf(t, 1)
	item, mentionKey := kept.Copies[0], kept.Keys["mention"]
	if item.Topic != roleTopic || item.MentionDedupeKeys[holder] != mentionKey || !strings.Contains(mentionKey, holder) {
		t.Fatalf("%s holds a copy on %q with the mention keys %v and the key %q, want the role topic with %s's own key", dispatchKeptCopiesFile, item.Topic, item.MentionDedupeKeys, mentionKey, holder)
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

	if _, err := harness.registry.Remove(ctx, holder, []string{contracts.RoleTopicPrefix + role}, store.RoleReleaseAuthority{Force: true}, nil); err != nil {
		t.Fatalf("release %s's claim of %s: %v", holder, role, err)
	}
	if claim, err := harness.registry.RoleClaim(ctx, role); err != nil || claim.HolderSessionID != "" {
		t.Fatalf("before the second copy is kept, role %s is claimed by %q (%v), want no session: the outbox keeps a copy for a role nobody holds", role, claim.HolderSessionID, err)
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
