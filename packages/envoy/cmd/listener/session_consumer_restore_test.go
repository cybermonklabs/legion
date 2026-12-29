package main

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/nats-io/nats.go"
)

func TestARegistrationRacedByAnotherListenersDeleteKeepsItsConsumer(t *testing.T) {
	t.Parallel()
	registering := newSessionConsumerReapRig(t)
	deleting := newSessionConsumerReapRig(t)
	const sessionID = "ses_two_listeners"
	registering.register(t, sessionID)
	ctx := testwait.Context(t)
	if _, err := deleting.sessions.Refresh(ctx, sessionID); err != nil {
		t.Fatalf("the second listener could not read the record of %s: %v", sessionID, err)
	}
	deleting.now.advance(3 * time.Minute)
	registering.requireConsumer(t, sessionID, "after its first registration")
	freezeRegistrationBudgets(registering.deps, deleting.deps)

	reaped := make(chan int, 1)
	var raced sync.Once
	registering.delivery.afterRegisterFilter = func() {
		raced.Do(func() {
			reaped <- deleting.reap(t)
			if info, err := registering.consumers.Info(ctx, sessionID); !errors.Is(err, bus.ErrSessionConsumerNotFound) {
				t.Errorf("the consumer of %s once the other listener's pass had deleted it: %+v, %v; want it gone, which is the window this registration answers in",
					sessionID, info, err)
			}
		})
	}
	answer := registering.register(t, sessionID)

	if answer.Delivery == nil || answer.Delivery.Mode != deliveryModeConsumer {
		t.Fatalf("the registration that raced the other listener's delete was answered delivery %+v, want %s",
			answer.Delivery, deliveryModeConsumer)
	}
	if records := testwait.Receive(t, "the other listener's reap count", reaped); records != 1 {
		t.Fatalf("the other listener's pass deleted %d records, want the one it judged gone", records)
	}
	registering.requireConsumer(t, sessionID, "after the delete another listener made while it registered")
	if _, state := registering.sessions.Lookup(sessionID); state != session.Live {
		t.Fatalf("%s is %s after the registration that raced the other listener's delete, want %s", sessionID, state, session.Live)
	}
}

func TestARestoredConsumerDoesNotOfferTheAckedFramesAgain(t *testing.T) {
	t.Parallel()
	rig := newRelayRigPatient(t)
	sessionID := "ses_acked_" + id.New()
	agent := contracts.LegacyAgentSubject(sessionID)
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	var written []contracts.Envelope
	var floor uint64
	for range 5 {
		item, seq := rig.storeEvent(t, agent)
		written = append(written, item)
		floor = seq
	}
	requireFrames(t, standIn.receive(t, len(written)), written...)
	awaitAcked(t, rig.consumers, sessionID, floor)
	registered := rig.entry(t, sessionID)
	recorded := registered.ConsumerStart
	if recorded > floor {
		t.Fatalf("the entry of %s records consumer start %d, above the floor %d it has acked through: this row needs a record whose start is below the floor",
			sessionID, recorded, floor)
	}

	ctx := testwait.Context(t)
	if err := rig.harness.sessions.Delete(ctx, sessionID); err != nil {
		t.Fatalf("delete the record of %s the delete below follows: %v", sessionID, err)
	}
	freezeRegistrationBudgets(rig.deps)
	raceTheDeleteWithARegistration(t, rig.deps.consumers, func() {
		if err := rig.harness.sessions.Put(sessionID, registered); err != nil {
			t.Errorf("write the record of %s back as the registration that raced its delete does: %v", sessionID, err)
		}
	})
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
	if !rig.deps.consumers.deleteConsumer(ctx, rig.deps, sessionID, nil) {
		t.Fatalf("the delete of %s's consumer reported it standing; want it gone, the bucket holding no record when the delete read it", sessionID)
	}

	info, err := rig.consumers.Info(ctx, sessionID)
	if err != nil {
		t.Fatalf("read the consumer restored for %s: %v", sessionID, err)
	}
	if info.Config.OptStartSeq != floor+1 {
		t.Fatalf("the restored consumer of %s starts at %d, want %d, the sequence after the floor it had acked through; its record names start %d",
			sessionID, info.Config.OptStartSeq, floor+1, recorded)
	}
	if info.NumPending != 0 {
		t.Fatalf("the restored consumer of %s holds %d messages for delivery, want none: it has acked every one the stream holds for it",
			sessionID, info.NumPending)
	}
	rig.noneThroughMarker(t, standIn, sessionID)
}

func TestASessionThatRacesADeleteThroughItsEntryWriteIsOfferedNothingItAcked(t *testing.T) {
	t.Parallel()
	rig := newRelayRigPatient(t)
	sessionID := "ses_entry_write_race_" + id.New()
	agent := contracts.LegacyAgentSubject(sessionID)
	deleteDeps := &listenerDeps{registry: rig.harness.registry, sessions: rig.harness.sessions}

	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	first, firstSeq := rig.storeEvent(t, agent)
	requireFrames(t, standIn.receive(t, 1), first)
	awaitAcked(t, rig.consumers, sessionID, firstSeq)
	freezeRegistrationBudgets(rig.deps)

	ctx := testwait.Context(t)
	var acked uint64
	var raced sync.Once
	rig.deps.consumers.afterRegisterFilter = func() {
		raced.Do(func() {
			var sent []contracts.Envelope
			for range 3 {
				item, seq := rig.storeEvent(t, agent)
				sent = append(sent, item)
				acked = seq
			}
			requireFrames(t, standIn.receive(t, len(sent)), sent...)
			awaitAcked(t, rig.consumers, sessionID, acked)
		})
	}
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	rig.deps.consumers.afterRegisterFilter = nil

	registered, err := rig.harness.sessions.Refresh(ctx, sessionID)
	if err != nil {
		t.Fatalf("read the record %s's registration wrote: %v", sessionID, err)
	}
	if err := rig.harness.sessions.Delete(ctx, sessionID); err != nil {
		t.Fatalf("delete the record of %s the delete below follows: %v", sessionID, err)
	}
	raceTheDeleteWithARegistration(t, rig.deps.consumers, func() {
		if _, _, err := rig.harness.sessions.PutWithin(ctx, sessionID, registered, nil); err != nil {
			t.Errorf("the entry write that raced the delete of %s: %v", sessionID, err)
		}
	})
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
	if !rig.deps.consumers.deleteConsumer(ctx, deleteDeps, sessionID, nil) {
		t.Fatalf("the delete of %s's consumer reported it standing; want it gone, the bucket holding no record when the delete read it", sessionID)
	}

	info, err := rig.consumers.Info(ctx, sessionID)
	if err != nil {
		t.Fatalf("read the consumer of %s after the delete that raced its registration: %v", sessionID, err)
	}
	if info.Config.OptStartSeq != acked+1 {
		t.Fatalf("the consumer of %s is back at %d, want %d, the sequence after the floor it had acked through when the delete read it",
			sessionID, info.Config.OptStartSeq, acked+1)
	}
	rig.noneThroughMarker(t, standIn, sessionID)
}

func TestARegistrationsOwnRepairDoesNotOfferTheAckedFramesAgain(t *testing.T) {
	t.Parallel()
	registering := newRelayRigPatient(t)
	deleting := newSessionConsumerRig(t)
	sessionID := "ses_register_repair_" + id.New()
	agent := contracts.LegacyAgentSubject(sessionID)
	standIn := startSessionStandIn(t, registering.url, sessionID, answerDone)
	registering.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	var written []contracts.Envelope
	var floor uint64
	for range 5 {
		item, seq := registering.storeEvent(t, agent)
		written = append(written, item)
		floor = seq
	}
	requireFrames(t, standIn.receive(t, len(written)), written...)
	awaitAcked(t, registering.consumers, sessionID, floor)
	freezeRegistrationBudgets(registering.deps, deleting.deps)

	ctx := testwait.Context(t)
	var raced sync.Once
	registering.deps.consumers.afterRegisterFilter = func() {
		raced.Do(func() {
			if err := deleting.deps.sessions.Delete(ctx, sessionID); err != nil {
				t.Errorf("the second listener could not delete the record of %s: %v", sessionID, err)
				return
			}
			if !deleting.deps.consumers.deleteConsumer(ctx, deleting.deps, sessionID, nil) {
				t.Errorf("the delete the second listener made of %s's consumer reported it standing; want it gone, the bucket holding no record of this registration yet", sessionID)
				return
			}
			if info, err := deleting.consumers.Info(ctx, sessionID); !errors.Is(err, bus.ErrSessionConsumerNotFound) {
				t.Errorf("the consumer of %s once the second listener's delete was done: %+v, %v; want it gone, which is the window this registration repairs in",
					sessionID, info, err)
			}
		})
	}
	awaitSessionConsumerStored(t, registering.harness.client.Conn, sessionID)
	registering.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	registering.deps.consumers.afterRegisterFilter = nil

	entry, err := registering.harness.sessions.Refresh(ctx, sessionID)
	if err != nil {
		t.Fatalf("read the record %s's registration wrote: %v", sessionID, err)
	}
	if entry.ConsumerStart > floor {
		t.Fatalf("the record of %s names consumer start %d, above the floor %d it has acked through: this row needs a start below that floor, which is the whole of what the repair's floor decides",
			sessionID, entry.ConsumerStart, floor)
	}

	registering.noneThroughMarker(t, standIn, sessionID)
}

func TestADeleteThatRacesARegistrationLeavesTheConsumerWithTheTopicItAnswered(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID = "ses_delete_row_lock"
	const followed = "notifications.dispatch.issue.DELLOCK.>"
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	freezeRegistrationBudgets(rig.deps)

	ctx := testwait.Context(t)
	var gone bool
	deleted := make(chan struct{})
	var raced sync.Once
	rig.deps.consumers.afterRegisterFilter = func() {
		raced.Do(func() {
			go func() {
				defer close(deleted)
				gone = rig.deps.consumers.deleteConsumer(ctx, rig.deps, sessionID, nil)
			}()
			awaitLockWaitOrDone(t, &rig.deps.consumers.locks, sessionID, deleted, "the consumer delete")
		})
	}
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", followed))
	rig.deps.consumers.afterRegisterFilter = nil
	testwait.Receive(t, "the consumer delete to finish", deleted)
	if gone {
		t.Fatalf("the delete that raced %s's registration reported its consumer gone; the bucket's leader holds the record that registration wrote, so the consumer that delivers to it must stand",
			sessionID)
	}

	requireFilters(t, rig, sessionID, followed)
	rig.store(t, "notifications.dispatch.issue.DELLOCK.comment")
	rig.awaitPending(t, sessionID, 1)
}

func TestADeleteRestoresTheConsumerOfASessionItsCacheHasNoRecordOf(t *testing.T) {
	t.Parallel()
	registering := newSessionConsumerRig(t)
	deleting := newSessionConsumerRig(t)
	const sessionID = "ses_cache_behind"
	registering.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	registering.store(t, contracts.LegacyAgentSubject(sessionID))
	registering.awaitPending(t, sessionID, 1)

	ctx := testwait.Context(t)
	registered, err := registering.harness.sessions.Refresh(ctx, sessionID)
	if err != nil {
		t.Fatalf("read the record of %s: %v", sessionID, err)
	}
	if err := deleting.deps.sessions.Delete(ctx, sessionID); err != nil {
		t.Fatalf("the second listener could not delete the record of %s: %v", sessionID, err)
	}
	awaitCacheHasNoRecord(t, deleting.deps.sessions, sessionID)
	deleting.deps.sessions.StopWatch()
	freezeRegistrationBudgets(registering.deps, deleting.deps)

	raceTheDeleteWithARegistration(t, deleting.deps.consumers, func() {
		if err := registering.harness.sessions.Put(sessionID, registered); err != nil {
			t.Errorf("the entry write that raced the delete of %s: %v", sessionID, err)
		}
	})
	if entry, err := deleting.deps.sessions.Get(sessionID); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("the cache of the deleting listener holds %+v (%v) for %s; this case needs it holding none, which is what the bucket read is for", entry, err, sessionID)
	}
	if !deleting.deps.consumers.deleteConsumer(ctx, deleting.deps, sessionID, nil) {
		t.Fatalf("the delete made on the listener whose cache holds no record of %s reported the consumer standing; want it gone, the bucket holding no record when the delete read it", sessionID)
	}

	info, err := deleting.consumers.Info(ctx, sessionID)
	if err != nil {
		t.Fatalf("the consumer of %s after that delete: %v; want it given back from the record the bucket holds", sessionID, err)
	}
	if info.NumPending != 1 {
		t.Fatalf("the consumer given back to %s holds %d messages for delivery, want the one stored for it since it registered",
			sessionID, info.NumPending)
	}
}

func TestADeleteRestoresTheConsumerWithTheTopicItsCacheHasNotHeardOf(t *testing.T) {
	t.Parallel()
	registering := newSessionConsumerRig(t)
	deleting := newSessionConsumerRig(t)
	const sessionID = "ses_topics_behind"
	const probe = "notifications.dispatch.issue.PROBE.>"
	registering.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	awaitCachedTopics(t, deleting.deps.registry, sessionID, contracts.LegacyAgentSubject(sessionID))
	deleting.deps.registry.StopWatch()

	ctx := testwait.Context(t)
	answer := registering.subscribe(t, consumerRegistration(sessionID, "epoch-2", probe))
	if answer.Delivery == nil || answer.Delivery.Mode != deliveryModeConsumer {
		t.Fatalf("the registration that added %s to %s was answered delivery %+v, want %s",
			probe, sessionID, answer.Delivery, deliveryModeConsumer)
	}
	if interest, ok := deleting.deps.registry.Cached(sessionID); !ok || slices.Contains(interest.Topics, probe) {
		t.Fatalf("the interest cache of the deleting listener holds %v (held %t) for %s; this case needs it holding the row without %s, which is what the bucket read is for",
			interest.Topics, ok, sessionID, probe)
	}
	registered, err := registering.harness.sessions.Refresh(ctx, sessionID)
	if err != nil {
		t.Fatalf("read the record that registration wrote for %s: %v", sessionID, err)
	}
	if err := deleting.deps.sessions.Delete(ctx, sessionID); err != nil {
		t.Fatalf("the second listener could not delete the record of %s: %v", sessionID, err)
	}
	freezeRegistrationBudgets(registering.deps, deleting.deps)

	raceTheDeleteWithARegistration(t, deleting.deps.consumers, func() {
		if err := registering.harness.sessions.Put(sessionID, registered); err != nil {
			t.Errorf("the entry write that raced the delete of %s: %v", sessionID, err)
		}
	})
	if !deleting.deps.consumers.deleteConsumer(ctx, deleting.deps, sessionID, nil) {
		t.Fatalf("the delete made on the listener whose cache is behind the row of %s reported the consumer standing; want it gone, the bucket holding no record when the delete read it", sessionID)
	}

	registering.store(t, "notifications.dispatch.issue.PROBE.comment")
	registering.awaitPending(t, sessionID, 1)
}

func TestARegistrationsOwnRepairGivesBackTheTopicAnotherListenersRestoreLeftOut(t *testing.T) {
	t.Parallel()
	registering := newSessionConsumerRig(t)
	deleting := newSessionConsumerRig(t)
	const sessionID = "ses_confirm_filter"
	const added = "notifications.dispatch.issue.CONFIRM.>"
	registering.subscribe(t, consumerRegistration(sessionID, "epoch-1"))

	ctx := testwait.Context(t)
	registering.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
	registered, err := registering.harness.sessions.Refresh(ctx, sessionID)
	if err != nil {
		t.Fatalf("read the record that registration wrote for %s: %v", sessionID, err)
	}
	freezeRegistrationBudgets(registering.deps, deleting.deps)

	var raced sync.Once
	registering.deps.consumers.afterRegisterFilter = func() {
		raced.Do(func() {
			if err := deleting.deps.sessions.Delete(ctx, sessionID); err != nil {
				t.Errorf("the second listener could not delete the record of %s: %v", sessionID, err)
				return
			}
			raceTheDeleteWithARegistration(t, deleting.deps.consumers, func() {
				if err := registering.harness.sessions.Put(sessionID, registered); err != nil {
					t.Errorf("the entry write that raced the delete of %s: %v", sessionID, err)
				}
			})
			if !deleting.deps.consumers.deleteConsumer(ctx, deleting.deps, sessionID, nil) {
				t.Errorf("the delete the second listener made inside the registration of %s reported the consumer standing; want it gone, the bucket holding no record when it read", sessionID)
				return
			}
			if filters := registering.filters(t, sessionID); slices.Contains(filters, added) {
				t.Errorf("the consumer the second listener gave back to %s filters on %v; this case needs it given back without %s, which is the row the bucket held when it read it",
					sessionID, filters, added)
			}
		})
	}
	answer := registering.subscribe(t, consumerRegistration(sessionID, "epoch-2", added))
	registering.deps.consumers.afterRegisterFilter = nil
	if answer.Delivery == nil || answer.Delivery.Mode != deliveryModeConsumer {
		t.Fatalf("the registration that added %s to %s was answered delivery %+v, want %s",
			added, sessionID, answer.Delivery, deliveryModeConsumer)
	}

	registering.store(t, "notifications.dispatch.issue.CONFIRM.comment")
	registering.awaitPending(t, sessionID, 1)
}

func raceTheDeleteWithARegistration(t *testing.T, m *sessionDelivery, write func()) {
	t.Helper()
	var registered sync.Once
	m.beforeRepairPlan = func() { registered.Do(write) }
	t.Cleanup(func() {
		awaitConsumerDeletes(t, m, "beforeRepairPlan is set back")
		m.beforeRepairPlan = nil
	})
}

func awaitLockWaitOrDone(t *testing.T, locks *sessionLocks, sessionID string, done <-chan struct{}, caller string) {
	t.Helper()
	testwait.Until(t, caller+" to wait for the consumer lock of "+sessionID+" or finish", func() (int, bool) {
		users := lockUsers(locks, sessionID)
		select {
		case <-done:
			return users, true
		default:
			return users, users >= 2
		}
	})
}

func awaitCacheHasNoRecord(t *testing.T, sessions *session.SessionRegistry, sessionID string) {
	t.Helper()
	testwait.Eventually(t, "the session cache to hear the delete of "+sessionID, func() bool {
		_, err := sessions.Get(sessionID)
		return errors.Is(err, nats.ErrKeyNotFound)
	})
}

func awaitCachedTopics(t *testing.T, registry *store.Registry, sessionID string, topics ...string) {
	t.Helper()
	testwait.Eventually(t, "the interest cache to hold "+sessionID+"'s row with "+strings.Join(topics, ", "), func() bool {
		interest, ok := registry.Cached(sessionID)
		if !ok {
			return false
		}
		for _, topic := range topics {
			if !slices.Contains(interest.Topics, topic) {
				return false
			}
		}
		return true
	})
}
