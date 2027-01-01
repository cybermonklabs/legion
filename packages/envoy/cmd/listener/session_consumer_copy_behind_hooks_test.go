//go:build testhooks

package main

import (
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestARepairStartsWhereTheNewestRecordNamesThoughTheCopyItCouldReadIsBehind(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		detached bool
	}{
		{"the repair a registration makes before its answer", false},
		{"the repair of a create that landed after its registration's answer", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const sessionID = "ses_repair_copy_behind"
			bucket := &copyBehindKV{}
			rig, clock, _, _ := heldCreateRig(t, session.WithSessionBucketWrap(bucket.wrap))
			name, _ := bus.SessionConsumerName(sessionID)
			agent := contracts.LegacyAgentSubject(sessionID)
			first := rig.store(t, agent)
			last := first
			for range 3 {
				last = rig.store(t, agent)
			}
			rig.subscribe(t, consumerResumeRegistration(sessionID, "epoch-1", rig.streamID(t), last))
			if start := rig.entry(t, sessionID).ConsumerStart; start != last+1 {
				t.Fatalf("the first record of %s names start %d, want %d, the sequence after its resume point", sessionID, start, last+1)
			}
			bucket.stopAt(t, sessionID)
			rig.deregister(t, sessionID, "")
			rig.requireNoConsumer(t, sessionID)

			from := first + 2
			deleted := false
			raceTheDeleteWithARegistration(t, rig.deps.consumers, func() {
				if err := rig.harness.client.JS().DeleteConsumer(bus.Stream, name); err != nil {
					t.Errorf("delete the consumer of %s under its repair: %v", sessionID, err)
					return
				}
				deleted = true
			})
			landed := make(chan string, 1)
			rig.deps.consumers.afterLand = func(landedID string) { landed <- landedID }
			var held *heldCreates
			if row.detached {
				held = holdCreates(t, rig, sessionID, nil)
			}
			answered := postAsync(rig, "/v1/interests/subscribe", consumerResumeRegistration(sessionID, "epoch-2", rig.streamID(t), from-1))
			if row.detached {
				testwait.Receive(t, "the restarted session's create to reach the hub", held.entered)
				clock.AwaitArmedAt(t, "the registration's grace for its create", clock.Now().Add(consumerCreateGrace))
				clock.Advance(consumerCreateGrace)
			}
			if status := testwait.Receive(t, "the restarted session's registration to answer", answered); status != http.StatusOK {
				t.Fatalf("the restarted session's registration answered %d, want 200", status)
			}
			if row.detached {
				held.let()
				testwait.Receive(t, "the create's landing to end its repair", landed)
			}
			if !deleted {
				t.Fatalf("no repair met the delete of the consumer of %s, so this row shows nothing", sessionID)
			}
			if start := rig.entry(t, sessionID).ConsumerStart; start != from {
				t.Fatalf("the newest record of %s names start %d, want %d, the sequence after its resume point", sessionID, start, from)
			}

			if start := rig.startSeq(t, sessionID); start != from {
				t.Fatalf("the repair created the consumer of %s at %d, want %d: the session asked for %d to %d again and gets none before %d", sessionID, start, from, from, last, start)
			}
			rig.awaitPending(t, sessionID, last+1-from)
		})
	}
}

func TestASecondListenersDeleteLeavesARestartedSessionTheMessagesItAskedForAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name              string
		behind, sameStart bool
	}{
		{"every copy of the session bucket is current", false, false},
		{"the copy that the second listener reads still holds the record from before the stop", true, false},
		{"the session asks for all that its first consumer had, so both consumers have one start", false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			checkSecondListenersDelete(t, row.behind, row.sameStart)
		})
	}
}

type copyBehindKV struct {
	natsgo.KeyValue
	held atomic.Pointer[natsgo.KeyValueEntry]
}

func (kv *copyBehindKV) wrap(old bus.KeyValue) bus.KeyValue {
	kv.KeyValue = old.Legacy()
	return bus.NewKeyValue(kv, old.WatchHandle(), old.Streams())
}

func (kv *copyBehindKV) stopAt(t *testing.T, key string) {
	t.Helper()
	entry, err := kv.KeyValue.Get(key)
	if err != nil {
		t.Fatalf("read the record of %s that the copy stops at: %v", key, err)
	}
	kv.held.Store(&entry)
}

func (kv *copyBehindKV) Get(key string) (natsgo.KeyValueEntry, error) {
	if held := kv.held.Load(); held != nil && (*held).Key() == key {
		return *held, nil
	}
	return kv.KeyValue.Get(key)
}

func checkSecondListenersDelete(t *testing.T, behind, sameStart bool) {
	const sessionID = "ses_sweep_two_deletes"
	url := testnats.URL(t)
	name, _ := bus.SessionConsumerName(sessionID)
	calls := clocktest.New(time.Now())
	listener := func(options ...session.SessionRegistryOption) (*sweepRig, *testnats.UnansweredRelay, func()) {
		link := testnats.StartUnansweredRelayOn(t, url, "$JS.API.CONSUMER.DELETE."+bus.Stream+"."+name)
		client, err := bus.ConnectOwningStream([]string{url}, heldClient(t, bus.WithReplicas(1))...)
		if err != nil {
			t.Fatalf("connect the listener: %v", err)
		}
		t.Cleanup(client.Close)
		now := heldSweepClock()
		rig := sweepOver(newSessionConsumerRigWithConnectionsAt(t, client, url, link.URL(), nil,
			[]bus.ConnectOption{bus.WithClock(calls)}, now.Now, append(sweepSessionOptions(time.Hour), options...)...), now)
		rig.deps.clock, rig.deps.consumers.clock = calls, calls
		held := make(chan struct{})
		release := sync.OnceFunc(func() { close(held) })
		t.Cleanup(release)
		link.HoldNext(held)
		return rig, link, release
	}
	stopping, stoppingLink, releaseStopping := listener()
	bucket := &copyBehindKV{}
	other, otherLink, releaseOther := listener(session.WithSessionBucketWrap(bucket.wrap))
	other.register(t, "ses_sweep_two_deletes_elsewhere")
	loop := other.startLoop(t, newSweepLoopClock())
	t.Cleanup(releaseOther)
	loop.intervals(t, 1)

	stopping.store(t, contracts.LegacyAgentSubject("ses_sweep_two_deletes_elsewhere"))
	stopping.register(t, sessionID)
	taken, asksFor := stopping.startSeq(t, sessionID), uint64(2)
	testwait.Until(t, "the other listener's copy to hold the record of "+sessionID, func() (session.State, bool) {
		_, state := other.harness.sessions.Lookup(sessionID)
		return state, state == session.Live
	})
	agent := contracts.LegacyAgentSubject(sessionID)
	last := uint64(0)
	for range 4 {
		last = stopping.store(t, agent)
	}
	stopping.settle(t, sessionID, 4)
	if sameStart {
		asksFor = 4
	}
	from := last + 1 - asksFor
	if sameStart && from != taken {
		t.Fatalf("the session asks for all from %d again, and its first consumer started at %d", from, taken)
	}

	if behind {
		bucket.stopAt(t, sessionID)
	}
	stopping.deregisterWithoutWaiting(t, sessionID, "")
	testwait.Until(t, "the stopping listener to send its delete", func() (int, bool) {
		sent := stoppingLink.Sent()
		return sent, sent == 1
	})
	testwait.Eventually(t, "the other listener to keep the name of "+sessionID+" for a delete", func() bool {
		failed := &other.deps.consumers.failed
		failed.mu.Lock()
		defer failed.mu.Unlock()
		_, kept := failed.ids[sessionID]
		return kept
	})
	loop.clock.Set(loop.clock.AwaitArmed(t, "the other listener's sweep to wait for its next instant", 1)[0])
	testwait.Until(t, "the other listener to send its delete", func() (int, bool) {
		sent := otherLink.Sent()
		return sent, sent == 1
	})
	releaseStopping()
	awaitConsumerDeletes(t, stopping.deps.consumers, "the session restarts")
	stopping.requireNoConsumer(t, sessionID)

	stopping.subscribe(t, consumerResumeRegistration(sessionID, "epoch-2", stopping.streamID(t), from-1))
	if start := stopping.startSeq(t, sessionID); start != from {
		t.Fatalf("the restarted session's consumer starts at %d, want %d, the sequence after its resume point", start, from)
	}
	releaseOther()
	loop.clock.AwaitArmed(t, "the other listener's sweep to end its pass", 1)

	if start := stopping.startSeq(t, sessionID); start != from {
		t.Fatalf("after the other listener's delete the consumer starts at %d, want %d: the session asked for %d to %d again and gets none of them", start, from, from, last)
	}
	stopping.awaitPending(t, sessionID, asksFor)
}
