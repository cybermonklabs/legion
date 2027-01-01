//go:build testhooks

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func standbyRegistrationRig(t *testing.T, active *relayRig, options ...session.SessionRegistryOption) *sessionConsumerRig {
	t.Helper()
	return newSessionConsumerRigOn(t, relayRigClient(t, active.url), active.url, options...)
}

func relayRegistrationBarrier(t *testing.T, rig *relayRig, run *relayRun) {
	t.Helper()
	mark := rig.deps.consumers.mark()
	rig.relays.registered(run.sessionID, false, mark, relayConsumerFloor{})
	testwait.Until(t, fmt.Sprintf("the original run to receive wake %d", mark), func() (uint64, bool) {
		select {
		case <-run.done:
			t.Fatal("the relay replaced the original run instead of waking it")
			return 0, false
		case got := <-run.resume:
			return got, got >= mark
		default:
			return 0, false
		}
	})
}

func relayRunHolding(t *testing.T, rig *relayRig, frame relayedFrame) *relayRun {
	t.Helper()
	var run *relayRun
	withHeldRelayFrame(t, rig, frame, func(held *relayFrame) { run = held.run })
	return run
}

func TestARegistrationThroughTheStandbyRestartsTheActivePodsRelay(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		standby bool
	}{
		{name: "a new epoch through the standby", standby: true},
		{name: "the active pods own registration restarts once"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newRelayRigPatient(t)
			answering := rig.sessionConsumerRig
			if row.standby {
				answering = standbyRegistrationRig(t, rig)
			}
			const sessionID = "ses_replicated_epoch"
			agent := contracts.LegacyAgentSubject(sessionID)
			standIn := startSessionStandIn(t, rig.url, sessionID, func(relayedFrame) []string {
				return []string{bus.RelayReplyReceived}
			})
			rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
			first, _ := rig.storeEvent(t, agent)
			frame := standIn.receive(t, 1)[0]
			requireFrames(t, []relayedFrame{frame}, first)
			old := relayRunHolding(t, rig, frame)
			second, _ := rig.storeEvent(t, agent)
			requireFrames(t, standIn.receive(t, 1), second)
			awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)

			answering.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
			again := standIn.receive(t, 2)
			requireFrames(t, again, first, second)
			run := relayRunHolding(t, rig, again[0])
			if run == old {
				t.Fatal("the new epoch kept the old relay run")
			}
			awaitEnded(t, old)
			relayRegistrationBarrier(t, rig, run)
			before := rig.sessionConsumer(t, sessionID)
			entry := rig.entry(t, sessionID)
			rig.relays.onChange(session.Change{SessionID: sessionID, Previous: &entry, Entry: &entry})
			relayRegistrationBarrier(t, rig, run)
			requireSameConsumer(t, "a delayed watch of the same registration", before, rig.sessionConsumer(t, sessionID))
			marker, _ := rig.storeEvent(t, agent)
			requireFrames(t, standIn.receive(t, 1), marker)
		})
	}

	t.Run("a late consumer create restarts the same epoch after the relay ended", func(t *testing.T) {
		t.Parallel()
		rig, relayClock := newRelayRigOnFakeClock(t)
		standby := standbyRegistrationRig(t, rig)
		const sessionID = "ses_replicated_ended"
		standIn := startSessionStandIn(t, rig.url, sessionID, nil)
		held := holdCreates(t, standby, sessionID, nil)
		fake := clocktest.New(time.Now())
		standby.deps.clock, standby.deps.consumers.clock = fake, fake
		landed := make(chan string, 1)
		standby.deps.consumers.afterLand = func(id string) { landed <- id }
		answers := make(chan *httptest.ResponseRecorder, 1)
		registerInBackground(standby, sessionID, answers)
		testwait.Receive(t, "the standby's consumer create to start", held.entered)
		grace := fake.Now().Add(consumerCreateGrace)
		fake.AwaitArmedAt(t, "the standby registration's create grace", grace)
		fake.Set(grace)
		decodeSubscribed(t, "the standby registration before its create landed", testwait.Receive(t, "the standby's answer", answers))
		owner := &outcomeRig{relayRig: rig}
		owner.awaitRelay(t, sessionID, "attempt its missing consumer", func(view relayView) bool { return view.owner != "" })
		old := owner.ownerOf(t, sessionID)
		outlastMissingConsumer(t, relayClock, relayClock.Now())
		awaitEnded(t, old)
		before, revision, err := standby.deps.sessions.GetRevision(sessionID)
		if err != nil {
			t.Fatalf("read the entry written before the create: %v", err)
		}
		item, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
		held.let()
		testwait.Receive(t, "the late create's landing", landed)
		after, rewritten, err := standby.deps.sessions.GetRevision(sessionID)
		if err != nil || rewritten <= revision || after.Epoch != before.Epoch || after.AdmissionToken != before.AdmissionToken {
			t.Fatalf("the late create left entry %+v at revision %d (%v), want the same registration rewritten after %d", after, rewritten, err, revision)
		}
		frame := standIn.receive(t, 1)[0]
		requireFrames(t, []relayedFrame{frame}, item)
	})

	t.Run("the active pods own late consumer create writes no entry", func(t *testing.T) {
		t.Parallel()
		rig := newRelayRigPatient(t)
		const sessionID = "ses_late_on_active"
		standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
		held := holdCreates(t, rig.sessionConsumerRig, sessionID, nil)
		landed := make(chan string, 1)
		rig.deps.consumers.afterLand = func(id string) { landed <- id }
		answerWhileCreateIsHeld(t, rig, sessionID, held)
		store := openSessionStore(t, rig.url)
		before := store.entry(t, sessionID)
		item, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
		held.let()
		testwait.Receive(t, "the late create's landing", landed)
		requireFrames(t, standIn.receive(t, 1), item)
		if after := store.entry(t, sessionID); after.revision != before.revision {
			t.Fatalf("the active pod's late create moved its session's entry from revision %d to %d, want no write", before.revision, after.revision)
		}
	})

	t.Run("a standby registration repair creates after the active relay ended", func(t *testing.T) {
		t.Parallel()
		rig, relayClock := newRelayRigOnFakeClock(t)
		standby := standbyRegistrationRig(t, rig)
		fake := clocktest.New(time.Now())
		standby.deps.clock, standby.deps.consumers.clock = fake, fake
		rewrites := newSessionRewrites(standby.deps.sessions, clock.Real(), nil, standby.harness.config.logger)
		standby.deps.consumers.rewrites = rewrites
		t.Cleanup(func() {
			rewrites.stopping()
			rewrites.close()
			rewrites.await(testwait.Context(t))
		})
		const sessionID = "ses_standby_registration_repair"
		agent := contracts.LegacyAgentSubject(sessionID)
		start, err := standby.deps.consumers.consumers.Ensure(testwait.Context(t), sessionID, []string{agent}, 0)
		if err != nil {
			t.Fatalf("create the consumer before the session registers: %v", err)
		}
		awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
		var deleted atomic.Bool
		standby.deps.consumers.afterRegisterFilter = func() {
			if deleted.CompareAndSwap(false, true) {
				if err := rig.harness.client.JS().DeleteConsumer(bus.Stream, start.Name); err != nil {
					t.Errorf("delete the consumer before the registration writes its entry: %v", err)
				}
			}
		}
		repair := newCausePause(t, sessionID)
		standby.deps.consumers.beforeRepairPlan = func() { repair.hold(sessionID) }
		answers := make(chan *httptest.ResponseRecorder, 1)
		registerInBackground(standby, sessionID, answers)
		testwait.Receive(t, "the standby registration to write its entry before repairing the consumer", repair.reached)
		if !deleted.Load() {
			t.Fatal("the consumer was not deleted before the entry was written")
		}
		before, revision, err := standby.deps.sessions.GetRevision(sessionID)
		if err != nil {
			t.Fatalf("read the registration's first entry write: %v", err)
		}
		owner := &outcomeRig{relayRig: rig}
		owner.awaitRelay(t, sessionID, "attempt its missing consumer before the repair", func(view relayView) bool { return view.owner != "" })
		old := owner.ownerOf(t, sessionID)
		outlastMissingConsumer(t, relayClock, relayClock.Now())
		awaitEnded(t, old)
		standIn := startSessionStandIn(t, rig.url, sessionID, nil)
		item, _ := rig.storeEvent(t, agent)
		repair.release()
		decodeSubscribed(t, "the standby registration whose repair recreated the consumer", testwait.Receive(t, "the standby registration's answer", answers))
		rewrites.await(testwait.Context(t))
		after, rewritten, err := standby.deps.sessions.GetRevision(sessionID)
		if err != nil || rewritten <= revision || after.Epoch != before.Epoch || after.AdmissionToken != before.AdmissionToken {
			t.Fatalf("the registration repair left entry %+v at revision %d (%v), want the same registration rewritten after %d", after, rewritten, err, revision)
		}
		frame := standIn.receive(t, 1)[0]
		requireFrames(t, []relayedFrame{frame}, item)
	})

	t.Run("a same epoch registration restarts an ended relay", func(t *testing.T) {
		t.Parallel()
		rig, relayClock := newRelayRigOnFakeClock(t)
		standby := standbyRegistrationRig(t, rig)
		const sessionID = "ses_replicated_ended_heartbeat"
		agent := contracts.LegacyAgentSubject(sessionID)
		if _, err := standby.deps.registry.Upsert(store.Interest{
			SessionID: sessionID, MachineID: "test-machine",
		}, []string{agent}); err != nil {
			t.Fatalf("store the session's interest: %v", err)
		}
		if err := standby.deps.sessions.Put(sessionID, session.SessionEntry{
			MachineID: "test-machine", Delivery: session.DeliveryConsumer, Epoch: "epoch-1", SelfSubscribed: true,
		}); err != nil {
			t.Fatalf("store the registration before its consumer exists: %v", err)
		}
		owner := &outcomeRig{relayRig: rig}
		owner.awaitRelay(t, sessionID, "attempt its missing consumer", func(view relayView) bool { return view.owner != "" })
		old := owner.ownerOf(t, sessionID)
		outlastMissingConsumer(t, relayClock, relayClock.Now())
		awaitEnded(t, old)
		standIn := startSessionStandIn(t, rig.url, sessionID, nil)
		standby.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
		item, _ := rig.storeEvent(t, agent)
		frame := standIn.receive(t, 1)[0]
		requireFrames(t, []relayedFrame{frame}, item)
	})

	t.Run("one registration tries an ended relay once", func(t *testing.T) {
		t.Parallel()
		rig, relayClock := newRelayRigOnFakeClock(t)
		owner := &outcomeRig{relayRig: rig}
		register := func(sessionID, token string) {
			t.Helper()
			if _, err := rig.deps.registry.Upsert(store.Interest{
				SessionID: sessionID, MachineID: "test-machine",
			}, []string{contracts.LegacyAgentSubject(sessionID)}); err != nil {
				t.Fatalf("store the interest of %s: %v", sessionID, err)
			}
			if err := rig.deps.sessions.Put(sessionID, session.SessionEntry{
				MachineID: "test-machine", Delivery: session.DeliveryConsumer, Epoch: "epoch-1", SelfSubscribed: true, AdmissionToken: token,
			}); err != nil {
				t.Fatalf("store the %s registration of %s: %v", token, sessionID, err)
			}
		}
		endedAfter := func(sessionID, previous string) *relayRun {
			t.Helper()
			owner.awaitRelay(t, sessionID, fmt.Sprintf("attempt its missing consumer in a run after %q", previous), func(view relayView) bool {
				return view.owner != "" && view.owner != previous
			})
			run := owner.ownerOf(t, sessionID)
			outlastMissingConsumer(t, relayClock, relayClock.Now())
			awaitEnded(t, run)
			return run
		}

		const sessionID = "ses_registration_tried_once"
		register(sessionID, "first")
		first := endedAfter(sessionID, "")
		heard := rig.deps.consumers.mark()
		register(sessionID, "second")
		second := endedAfter(sessionID, first.id)
		rig.relays.registered(sessionID, false, heard, relayConsumerFloor{})
		for _, later := range []string{"ses_registration_later_one", "ses_registration_later_two"} {
			register(later, "first")
			endedAfter(later, "")
		}
		if run := owner.ownerOf(t, sessionID); run != second {
			t.Fatalf("the registration that run %s tried started run %s when its route reported it, want no other run", second.id, run.id)
		}
		register(sessionID, "third")
		endedAfter(sessionID, second.id)
	})

	for _, row := range []struct {
		name string
		gap  bool
	}{
		{name: "the same epoch wakes a paused relay"},
		{name: "a new admission token wakes a paused relay despite a coalesced repository gap mark", gap: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var gate *loopGate
			rig, fake := newRelayRigOnFakeClock(t, func(relays *sessionRelays) {
				gate = newLoopGate(t, relays)
			})
			standby := standbyRegistrationRig(t, rig)
			const sessionID = "ses_replicated_paused"
			standIn, first, second, deadline := pauseSessionRelay(t, rig, fake, sessionID)
			requireRelayStillPaused(t, fake, deadline, standIn)
			run := (&outcomeRig{relayRig: rig}).ownerOf(t, sessionID)
			before := rig.sessionConsumer(t, sessionID)
			entry, revision, err := rig.deps.sessions.GetRevision(sessionID)
			if err != nil || entry.AdmissionToken == "" || entry.RepositoryGap != "" {
				t.Fatalf("the paused registration is %+v at revision %d (%v), want an admission token and no repository gap", entry, revision, err)
			}
			if row.gap {
				gate.holdLoop(t, rig.relays)
				if err := standby.deps.sessions.SetRepositoryGap(testwait.Context(t), sessionID, "a-gap-mark", nil); err != nil {
					t.Fatalf("mark the session's repository gap before the standby registration: %v", err)
				}
			}
			standby.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
			after, rewritten, err := standby.deps.sessions.GetRevision(sessionID)
			if err != nil || rewritten <= revision || after.AdmissionToken == "" || after.AdmissionToken == entry.AdmissionToken ||
				after.Epoch != entry.Epoch || after.MachineID != entry.MachineID || after.Delivery != entry.Delivery || !after.SelfSubscribed {
				t.Fatalf("the standby registration left %+v at revision %d (%v), want a new admission token after revision %d with the same epoch, machine and consumer delivery", after, rewritten, err, revision)
			}
			if row.gap && after.RepositoryGap != "a-gap-mark" {
				t.Fatalf("the standby registration kept repository gap %q, want a-gap-mark", after.RepositoryGap)
			}
			testwait.Until(t, "the active pod to cache the standby registration", func() (uint64, bool) {
				cached, got, err := rig.deps.sessions.GetRevision(sessionID)
				return got, err == nil && got == rewritten && cached.AdmissionToken == after.AdmissionToken && cached.RepositoryGap == after.RepositoryGap
			})
			gate.release()
			probe := standIn.receive(t, 1)[0]
			requireFrames(t, []relayedFrame{probe}, first)
			if relayRunHolding(t, rig, probe) != run {
				t.Fatal("the same-epoch registration replaced the paused run instead of waking it")
			}
			requireSameConsumer(t, "the same-epoch registration's pause probe", before, rig.sessionConsumer(t, sessionID))
			standIn.silent.Store(false)
			standIn.reply(probe, bus.RelayReplyReceived)
			standIn.reply(probe, bus.RelayReplyDone)
			frame := standIn.receive(t, 1)[0]
			if frame.item.EventID == first.EventID {
				frame = standIn.receive(t, 1)[0]
			}
			requireFrames(t, []relayedFrame{frame}, second)
			awaitAcked(t, rig.consumers, sessionID, frame.seq)
			entry = rig.entry(t, sessionID)
			rig.relays.onChange(session.Change{SessionID: sessionID, Previous: &entry, Entry: &entry})
			relayRegistrationBarrier(t, rig, run)
			before = rig.sessionConsumer(t, sessionID)
			rig.noneThroughMarker(t, standIn, sessionID)
			requireSameConsumer(t, "a repeated cache notification of the same admission", before, rig.sessionConsumer(t, sessionID))
			if _, state := rig.deps.sessions.Lookup(sessionID); state != session.Live {
				t.Fatalf("the registered session reads %s after resume, want live", state)
			}
			requireOnePause(t, rig, sessionID)
		})
	}

	t.Run("a same epoch heartbeat leaves a running relay alone", func(t *testing.T) {
		t.Parallel()
		rig := newRelayRigPatient(t)
		standby := standbyRegistrationRig(t, rig)
		const sessionID = "ses_replicated_heartbeat"
		standIn := startSessionStandIn(t, rig.url, sessionID, func(relayedFrame) []string {
			return []string{bus.RelayReplyReceived}
		})
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
		item, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
		frame := standIn.receive(t, 1)[0]
		requireFrames(t, []relayedFrame{frame}, item)
		run := relayRunHolding(t, rig, frame)
		before := rig.sessionConsumer(t, sessionID)
		standby.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
		entry := standby.entry(t, sessionID)
		testwait.Until(t, "the active pod to hear the standby's heartbeat", func() (string, bool) {
			got := rig.entry(t, sessionID)
			return got.AdmissionToken, got.AdmissionToken == entry.AdmissionToken
		})
		relayRegistrationBarrier(t, rig, run)
		requireSameConsumer(t, "the standby's same-epoch heartbeat", before, rig.sessionConsumer(t, sessionID))
		marker, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
		requireFrames(t, standIn.receive(t, 1), marker)
	})

	for _, row := range []struct {
		name  string
		write func(t *testing.T, rig *relayRig, sessionID string)
	}{
		{name: "a repository gap mark wakes no relay", write: func(t *testing.T, rig *relayRig, sessionID string) {
			if err := rig.harness.sessions.SetRepositoryGap(testwait.Context(t), sessionID, "a-gap-mark", nil); err != nil {
				t.Fatalf("mark the session's repository gap: %v", err)
			}
		}},
		{name: "a second delivery of the same entry wakes no relay", write: func(t *testing.T, rig *relayRig, sessionID string) {
			entry := rig.entry(t, sessionID)
			rig.relays.onChange(session.Change{SessionID: sessionID, Previous: &entry, Entry: &entry})
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newRelayRigPatient(t)
			const sessionID = "ses_entry_no_registration"
			standIn := startSessionStandIn(t, rig.url, sessionID, func(relayedFrame) []string {
				return []string{bus.RelayReplyReceived}
			})
			rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
			item, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
			frame := standIn.receive(t, 1)[0]
			requireFrames(t, []relayedFrame{frame}, item)
			run := relayRunHolding(t, rig, frame)
			relayRegistrationBarrier(t, rig, run)

			before := rig.deps.consumers.mark()
			row.write(t, rig, sessionID)
			rig.relays.registered(sessionID, false, before, relayConsumerFloor{})
			if got := testwait.Receive(t, "the wake of the registration marked before the write", run.resume); got != before {
				t.Fatalf("the run was woken at mark %d, want %d alone: the write counted as a registration", got, before)
			}
		})
	}
}

func answerWhileCreateIsHeld(t *testing.T, rig *relayRig, sessionID string, held *heldCreates) subscribeAnswer {
	t.Helper()
	fake := clocktest.New(time.Now())
	rig.deps.clock, rig.deps.consumers.clock = fake, fake
	answers := make(chan *httptest.ResponseRecorder, 1)
	registerInBackground(rig.sessionConsumerRig, sessionID, answers)
	testwait.Receive(t, "the registration's create to reach the hub", held.entered)
	grace := fake.Now().Add(consumerCreateGrace)
	fake.AwaitArmedAt(t, "the registration's grace for its create", grace)
	fake.Set(grace)
	return decodeSubscribed(t, "the registration whose create is held", testwait.Receive(t, "the registration's answer", answers))
}

func TestAConsumerCreatedPastItsBoundIsRelayedWithoutAnotherRegistration(t *testing.T) {
	t.Parallel()
	rig, relayClock := newRelayRigOnFakeClock(t)
	const sessionID = "ses_created_past_bound"
	agent := contracts.LegacyAgentSubject(sessionID)
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	held := holdCreates(t, rig.sessionConsumerRig, sessionID, errors.New("the hub answered no create in this test"))
	answer := answerWhileCreateIsHeld(t, rig, sessionID, held)
	item, _ := rig.storeEvent(t, agent)
	awaitLogLine(t, rig, "session relay paused: the session's consumer create is in flight")
	held.let()
	awaitLines(t, rig, relayFoundNoConsumer, sessionID, 1)
	if _, err := rig.consumers.Ensure(testwait.Context(t), sessionID, []string{agent}, answer.Delivery.ConsumerStart); err != nil {
		t.Fatalf("finish the create of %s after its bound: %v", sessionID, err)
	}
	lookForConsumer(t, relayClock, relayClock.Now(), 0)
	requireFrames(t, standIn.receive(t, 1), item)
}

func TestARegistrationsRepairThatMakesTheConsumerStartsTheRelayThatEndedMeanwhile(t *testing.T) {
	t.Parallel()
	m := startMissingConsumer(t)
	outlastMissingConsumer(t, m.fake, m.missed)
	m.awaitRelayEnded(t)
	delivery := m.deps.consumers
	floor := repairFloor{seq: m.floor, created: m.entry(t, m.sessionID).ConsumerCreatedAt}
	unlock := delivery.locks.lock(m.sessionID)
	repair := delivery.confirmRegistered(testwait.Context(t), m.deps, m.sessionID, floor, &unlock)
	unlock()
	if !repair.created {
		t.Fatalf("the registration's repair ended %+v, want the missing consumer made", repair)
	}
	m.requireRelayed(t)
}

func TestALateConsumerCreateRewritesOnlyTheEntryThatStillStands(t *testing.T) {
	t.Parallel()
	for _, removed := range []bool{false, true} {
		t.Run(fmt.Sprintf("removed=%t", removed), func(t *testing.T) {
			t.Parallel()
			probe := &bucketWriteProbe{}
			rig := newSessionConsumerRig(t, session.WithSessionBucketWrap(probe.wrap))
			fake := clocktest.New(time.Now())
			rig.deps.clock, rig.deps.consumers.clock = fake, fake
			const sessionID = "ses_late_create_entry_race"
			raw, err := rig.harness.client.JS().KeyValue(bus.SessionBucket)
			if err != nil {
				t.Fatalf("open the session bucket: %v", err)
			}
			var racing atomic.Bool
			var raced atomic.Int32
			var newer []byte
			probe.beforeUpdate = func(key string) {
				if key != sessionID || !racing.CompareAndSwap(true, false) {
					return
				}
				raced.Add(1)
				if removed {
					if err := raw.Delete(key); err != nil {
						t.Errorf("remove the entry before the late rewrite: %v", err)
					}
				} else if _, err := raw.Put(key, newer); err != nil {
					t.Errorf("store a newer registration before the late rewrite: %v", err)
				}
			}
			landed := make(chan string, 1)
			rig.deps.consumers.afterLand = func(id string) { landed <- id }
			held := holdCreates(t, rig, sessionID, nil)
			answers := make(chan *httptest.ResponseRecorder, 1)
			registerInBackground(rig, sessionID, answers)
			testwait.Receive(t, "the consumer create to start", held.entered)
			grace := fake.Now().Add(consumerCreateGrace)
			fake.AwaitArmedAt(t, "the registration's create grace", grace)
			fake.Set(grace)
			decodeSubscribed(t, "the registration before its create landed", testwait.Receive(t, "the registration's answer", answers))
			entry := rig.entry(t, sessionID)
			entry.Epoch, entry.AdmissionToken, entry.Title = "epoch-newer", "newer-registration", "the newer registration"
			newer, err = json.Marshal(entry)
			if err != nil {
				t.Fatalf("encode the newer registration: %v", err)
			}
			racing.Store(true)
			held.let()
			testwait.Receive(t, "the late create's landing after the entry race", landed)
			if got := raced.Load(); got != 1 {
				t.Fatalf("the late entry write met %d races, want one", got)
			}
			stored, err := raw.Get(sessionID)
			if removed {
				if !errors.Is(err, natsgo.ErrKeyNotFound) && !errors.Is(err, natsgo.ErrKeyDeleted) {
					t.Fatalf("the late create brought back the removed entry: %v, %v", stored, err)
				}
			} else if err != nil || !bytes.Equal(stored.Value(), newer) {
				t.Fatalf("the late create replaced the newer registration: entry %v, error %v", stored, err)
			}
		})
	}
}
