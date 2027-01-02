//go:build testhooks

package main

import (
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestARemovalThatTheKnownSessionRecordDoesNotHoldIsUnavailable(t *testing.T) {
	t.Parallel()
	const unfollow = native.DispatchEndpointInterestsUnfollow
	const follower, topic, kept = "ses_unrecorded_removal", "notifications.team.unrecorded", "notifications.team.recorded"
	rig := newEndpointsRig(t)
	var unanswered atomic.Bool
	rig.deps.known = openKnownSessionsOn(t, rig.harness.client.Conn, rig.clock.Now, session.WithKnownSessionBucketWrap(func(kv bus.KeyValue) bus.KeyValue {
		return bus.NewKeyValue(sessionReadFault{KeyValue: kv.Legacy(), leader: kv, fault: func(string) error {
			if unanswered.Load() {
				return errors.New("the bucket did not answer")
			}
			return nil
		}}, kv.WatchHandle(), kv.Streams())
	}))
	opened := rig.deps.known
	rig.register(t, follower, map[string]any{"topics": []string{topic, kept}})
	rig.serve(t)
	recorded := func() []string {
		record, _ := opened.Get(follower)
		return record.Topics
	}
	if topics := recorded(); !slices.Contains(topics, topic) {
		t.Fatalf("control: the record of %s holds the topics %v before the removal, want %s among them", follower, topics, topic)
	}
	removal := map[string]any{"session_id": follower, "topics": []string{topic}, "asker": map[string]any{"kind": listenerwire.UnfollowAskerPerson}}

	unanswered.Store(true)
	requireRefusal(t, "a removal whose record is not written", rig.ask(t, unfollow, removal),
		listenerwire.DispatchOutcomeUnavailable, listenerwire.DispatchUnavailableFailed)
	unanswered.Store(false)
	rig.deps.known = &session.KnownSessions{}
	requireRefusal(t, "a removal while the records cannot be read", rig.ask(t, unfollow, removal),
		listenerwire.DispatchOutcomeUnavailable, listenerwire.DispatchUnavailableRefilling)
	rig.deps.known = opened
	if topics := recorded(); !slices.Contains(topics, topic) {
		t.Fatalf("control: the record of %s holds the topics %v after the failed writes, want %s among them still", follower, topics, topic)
	}

	requireSameJSON(t, "the removal repeated once the record can be written", rig.ask(t, unfollow, removal),
		map[string]any{"outcome": listenerwire.DispatchOutcomeRemoved, "removed": []string{topic}})
	if topics := recorded(); slices.Contains(topics, topic) || !slices.Contains(topics, kept) {
		t.Fatalf("the record of %s holds the topics %v after the removal, want %s without %s", follower, topics, kept, topic)
	}

	rows, err := rig.harness.client.JS().KeyValue(bus.InterestBucket)
	if err != nil {
		t.Fatalf("open the interest bucket: %v", err)
	}
	if err := rows.Delete(follower); err != nil {
		t.Fatalf("delete the interest row of %s: %v", follower, err)
	}
	testwait.Eventually(t, "the listener's copy to drop the row", func() bool {
		held, _ := rig.ask(t, native.DispatchEndpointInterestsList, map[string]any{"subject": kept})["interests"].([]any)
		return len(held) == 0
	})
	unanswered.Store(true)
	requireSameJSON(t, "a removal that takes nothing while the record is not written", rig.ask(t, unfollow, removal),
		map[string]any{"outcome": listenerwire.DispatchOutcomeRemoved, "removed": []string{}})
	const line = "known-session record not written after an interest change"
	if lines := linesIn(rig.harness.logs.String(), line, map[string]any{"session_id": follower}); len(lines) != 1 {
		t.Errorf("the listener logged %q %d times for %s, want once", line, len(lines), follower)
	}
}

func TestTheResolveAsksTheLeaderForASessionThatItsCopyLacks(t *testing.T) {
	t.Parallel()
	const stopped, unknown = "ses_lacking_stopped", "ses_lacking_unknown"
	rig := newEndpointsRig(t)
	held := heldToTheGiveUp(t)
	rig.deps.clock = held
	var silentFor atomic.Int64
	released := make(chan struct{})
	close(released)
	behind := openKnownSessionsOn(t, rig.harness.client.Conn, rig.clock.Now, session.WithKnownSessionBucketWrap(func(kv bus.KeyValue) bus.KeyValue {
		return bus.NewKeyValue(stalledReadKV{
			KeyValue: kv.Legacy(), leader: kv, began: &testwait.Stream[stalledRead]{}, released: released,
			stalls: func(read stalledRead) bool {
				bound := time.Duration(silentFor.Load())
				if bound == 0 {
					return false
				}
				held.Advance(bound)
				if read.ctx.Err() == nil {
					t.Errorf("the read of the record of %s goes on after %s, the bound of the entry's read", read.key, bound)
				}
				return true
			},
		}, kv.WatchHandle(), kv.Streams())
	}))
	behind.StopWatch()
	rig.register(t, stopped, deliveryModes(nil))
	rig.stop(t, stopped)
	if _, recorded, err := behind.Lookup(stopped); recorded || err != nil {
		t.Fatalf("control: the copy behind answers recorded %t (%v) for %s, want a served copy that lacks the record", recorded, err, stopped)
	}
	rig.serve(t)

	for _, project := range []any{nil, "PRIV"} {
		for sessionID, state := range map[string]string{stopped: listenerwire.ResolvedStopped, unknown: listenerwire.ResolvedUnknown} {
			for form, asked := range map[string]struct {
				request map[string]any
				bound   time.Duration
			}{
				"send": {resolveRequest(dispatchItem(sessionID), sessionID, map[string]any{"project": project}), sendRequestBound(sendSessionReadTimeout)},
				"read": {map[string]any{"read_only": listenerwire.ResolveReadSend, "session_id": sessionID, "project": project}, sendRequestBound(roleHolderReadTimeout)},
			} {
				what := fmt.Sprintf("a %s for %s of the project %v", form, sessionID, project)
				rig.deps.known = rig.known
				want := rig.resolve(t, asked.request)
				if resolved, _ := want["session"].(map[string]any); want["outcome"] != state && resolved["state"] != state {
					t.Fatalf("control: %s is answered %v from a copy that is not behind, want %s", what, want, state)
				}
				rig.deps.known = behind
				requireSameJSON(t, what+" from a copy behind", rig.resolve(t, asked.request), want)
				silentFor.Store(int64(asked.bound))
				requireRefusal(t, what+" from a copy behind, the leader silent", rig.resolve(t, asked.request),
					listenerwire.DispatchOutcomeUnavailable, listenerwire.DispatchUnavailableFailed)
				silentFor.Store(0)
			}
		}
	}
}
