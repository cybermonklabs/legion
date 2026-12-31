package main

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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

func TestALateDeletesRepairStartsWhereTheRestartedSessionWasPromised(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		found bool
		skips uint64
	}{
		{"the session asked for settled messages again, and the delete takes its new consumer", false, 2},
		{"the session came back to its old consumer, and the delete takes that one", true, 4},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const sessionID = "ses_late_delete"
			url := testnats.URL(t)
			name, _ := bus.SessionConsumerName(sessionID)
			link := testnats.StartUnansweredRelayOn(t, url, "$JS.API.CONSUMER.DELETE."+bus.Stream+"."+name)
			client, err := bus.ConnectOwningStream([]string{url}, heldClient(t, bus.WithReplicas(1))...)
			if err != nil {
				t.Fatalf("connect the listeners: %v", err)
			}
			t.Cleanup(client.Close)
			calls := clocktest.New(time.Now())
			deleting := newSessionConsumerRigWithConnections(t, client, url, link.URL(), nil, []bus.ConnectOption{bus.WithClock(calls)})
			deleting.deps.clock, deleting.deps.consumers.clock = calls, calls
			restarting := newSessionConsumerRigWithConnections(t, client, url, url, nil, nil)

			deleting.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
			agent := contracts.LegacyAgentSubject(sessionID)
			first := deleting.store(t, agent)
			for range 3 {
				deleting.store(t, agent)
			}
			deleting.settle(t, sessionID, 4)
			held := make(chan struct{})
			release := sync.OnceFunc(func() { close(held) })
			t.Cleanup(release)
			link.HoldNext(held)
			deleting.deregisterWithoutWaiting(t, sessionID, "")
			testwait.Until(t, "the delete to be sent", func() (int, bool) {
				sent := link.Sent()
				return sent, sent == 1
			})

			again := consumerRegistration(sessionID, "epoch-2")
			if !row.found {
				if err := client.JS().DeleteConsumer(bus.Stream, name); err != nil {
					t.Fatalf("delete the old consumer of %s: %v", sessionID, err)
				}
				again = consumerResumeRegistration(sessionID, "epoch-2", restarting.streamID(t), first+1)
			}
			restarting.subscribe(t, again)
			release()
			awaitConsumerDeletes(t, deleting.deps.consumers, "the consumer's start is read")

			if start, want := restarting.startSeq(t, sessionID), first+row.skips; start != want {
				t.Fatalf("after the late delete the consumer starts at %d, want %d", start, want)
			}
		})
	}
}

func TestAnAckFloorCountsOnlyForTheConsumerThatTheSessionsRecordNames(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID = "ses_floor_of_which_consumer"
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	info, err := rig.consumers.Info(testwait.Context(t), sessionID)
	if err != nil {
		t.Fatalf("read the consumer of %s: %v", sessionID, err)
	}
	created := rig.entry(t, sessionID).ConsumerCreatedAt
	if created.IsZero() || !created.Equal(info.Created) {
		t.Fatalf("the record of %s names a consumer created at %v, want %v", sessionID, created, info.Created)
	}

	const recordStart, floor = uint64(3), uint64(6)
	for _, row := range []struct {
		name           string
		recorded, read time.Time
		want           uint64
	}{
		{"the floor of the consumer that the record names", created, created, floor + 1},
		{"the floor of a consumer created a nanosecond earlier", created, created.Add(-time.Nanosecond), recordStart},
		{"a floor read from no consumer", created, time.Time{}, recordStart},
		{"a record that names no creation time", time.Time{}, created, recordStart},
		{"neither the record nor the floor names a consumer", time.Time{}, time.Time{}, recordStart},
	} {
		entry := rig.entry(t, sessionID)
		entry.ConsumerStart, entry.ConsumerCreatedAt = recordStart, row.recorded
		if err := rig.harness.sessions.Put(sessionID, entry); err != nil {
			t.Fatalf("%s: write the record: %v", row.name, err)
		}
		target, finding, err := rig.deps.consumers.registeredTarget(testwait.Context(t), rig.deps, sessionID, repairFloor{seq: floor, created: row.read}, repairAfterDelete)
		if err != nil || finding != registeredTargetBuilt {
			t.Fatalf("%s: the repair's target = %v, %v; want it built", row.name, finding, err)
		}
		if target.start != row.want {
			t.Errorf("%s: the repair starts at %d, want %d", row.name, target.start, row.want)
		}
	}
}

func TestARestartCountsTheStartOfARecordOnlyWhereItCameAfterTheRestartsRead(t *testing.T) {
	t.Parallel()
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	const sessionID, recordStart = "ses_owed_since_the_read", uint64(3)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	created := rig.entry(t, sessionID).ConsumerCreatedAt
	if created.IsZero() {
		t.Fatalf("the record of %s names no consumer", sessionID)
	}
	for _, row := range []struct {
		name         string
		recorded     time.Time
		writtenAfter time.Duration
		want         uint64
	}{
		{"a record that names a consumer created a nanosecond later", created.Add(time.Nanosecond), -time.Hour, recordStart},
		{"a record that names the consumer that was read", created, time.Hour, 0},
		{"a record that names a consumer created a nanosecond earlier", created.Add(-time.Nanosecond), time.Hour, 0},
		{"a record that names no consumer, written after the read", time.Time{}, time.Millisecond, recordStart},
		{"a record that names no consumer, written before the read", time.Time{}, -time.Millisecond, 0},
	} {
		entry := rig.entry(t, sessionID)
		entry.ConsumerStart, entry.ConsumerCreatedAt = recordStart, row.recorded
		if err := rig.harness.sessions.Put(sessionID, entry); err != nil {
			t.Fatalf("%s: write the record: %v", row.name, err)
		}
		written := time.UnixMilli(rig.entry(t, sessionID).UpdatedAt)
		owed, err := rig.relays.owedSince(testwait.Context(t), sessionID, bus.ConsumerRead{Created: created, At: written.Add(-row.writtenAfter)})
		if err != nil || owed != row.want {
			t.Errorf("%s: the restart owes the session the start %d, %v; want %d", row.name, owed, err, row.want)
		}
	}
}

func (rig *sessionConsumerRig) settle(t *testing.T, sessionID string, count int) {
	t.Helper()
	name, _ := bus.SessionConsumerName(sessionID)
	pull, err := rig.harness.client.JS().PullSubscribe("", name, nats.Bind(bus.Stream, name))
	if err != nil {
		t.Fatalf("pull from the consumer of %s: %v", sessionID, err)
	}
	for settled := 0; settled < count; {
		messages, err := pull.Fetch(count-settled, nats.Context(testwait.Context(t)))
		if err != nil {
			t.Fatalf("read the messages of %s: %v", sessionID, err)
		}
		for _, message := range messages {
			if err := message.AckSync(); err != nil {
				t.Fatalf("confirm a message of %s: %v", sessionID, err)
			}
			settled++
		}
	}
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

type sessionUnderARestart struct {
	id          string
	restarting  *relayRig
	other       *sessionConsumerRig
	asked, held uint64
}

func newSessionUnderARestart(t *testing.T, sessionID string) sessionUnderARestart {
	t.Helper()
	url := testnats.URL(t)
	client := relayRigClient(t, url)
	restarting := newRelayRigUnownedOn(t, client, url, relayPauseFirst, relayPauseMax)
	restarting.relays.clock = clocktest.WithNow(clocktest.New(time.Unix(0, 0)), time.Now)
	other := newSessionConsumerRigWithConnectionsAt(t, client, url, url, nil, nil, time.Now)

	agent := contracts.LegacyAgentSubject(sessionID)
	restarting.store(t, contracts.LegacyAgentSubject(sessionID+"_bystander"))
	restarting.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	confirmed := restarting.store(t, agent)
	restarting.settle(t, sessionID, 1)
	held := restarting.store(t, agent)
	pullAsAnEndedListener(t, restarting, sessionID, held)
	leavePullRequest(t, restarting, sessionID)
	awaitAckState(t, restarting.consumers, sessionID, 1, confirmed)
	s := sessionUnderARestart{id: sessionID, restarting: restarting, other: other, asked: confirmed, held: held}
	s.awaitStored(t)
	return s
}

func (s sessionUnderARestart) awaitStored(t *testing.T) {
	t.Helper()
	awaitSessionConsumerStored(t, s.other.harness.client.Conn, s.id)
}

func (s sessionUnderARestart) restart(ctx context.Context) {
	if _, pull, _ := s.restarting.relays.restart(ctx, &relayRun{sessionID: s.id, resume: make(chan uint64, 1)}); pull != nil {
		pull.Stop()
	}
}

func (s sessionUnderARestart) returnsAt(t *testing.T, start uint64) string {
	t.Helper()
	return consumerResumeRegistration(s.id, "epoch-2", s.other.streamID(t), start-1)
}

func (s sessionUnderARestart) requireRestartedLater(t *testing.T) {
	t.Helper()
	if start := s.other.startSeq(t, s.id); start != s.held {
		t.Fatalf("control: the restart made the consumer of %s at %d, want %d, the message that awaits an ack", s.id, start, s.held)
	}
	s.awaitStored(t)
}

func (s sessionUnderARestart) requireAsked(t *testing.T) {
	t.Helper()
	if start := s.other.startSeq(t, s.id); start != s.asked {
		t.Fatalf("the consumer of %s starts at %d, want %d, the start that the session asked for when it returned", s.id, start, s.asked)
	}
	s.other.awaitHeld(t, s.id, 2)
}

func TestARestartWhoseDeleteTakesAReturnedSessionsConsumerMakesItAtTheStartAsked(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, sessionID string
		unnamed         bool
	}{
		{name: "the session's record names the consumer that the delete takes", sessionID: "ses_returned_under_a_delete"},
		{name: "the session's record names no consumer yet", sessionID: "ses_returned_unnamed", unnamed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newSessionUnderARestart(t, row.sessionID)
			ctx := testwait.Context(t)
			returned := false
			s.restarting.deps.consumers.consumers.SetDeleteSendFault(func(string) error {
				if returned {
					return nil
				}
				returned = true
				s.other.deregister(t, s.id, "")
				s.other.subscribe(t, s.returnsAt(t, s.asked))
				if row.unnamed {
					entry, err := s.other.harness.sessions.RefreshFromLeader(ctx, s.id)
					if err != nil {
						t.Fatalf("read the record of %s: %v", s.id, err)
					}
					entry.ConsumerCreatedAt = time.Time{}
					if err := s.other.harness.sessions.Put(s.id, entry); err != nil {
						t.Fatalf("write the record of %s without its consumer: %v", s.id, err)
					}
				}
				s.awaitStored(t)
				return nil
			})
			s.restart(ctx)
			if !returned {
				t.Fatalf("control: the restart of %s sent no delete", s.id)
			}
			s.requireAsked(t)
		})
	}
}

func TestASessionThatReturnsAfterARestartMadeItsConsumerStartsWhereItAsks(t *testing.T) {
	t.Parallel()
	s := newSessionUnderARestart(t, "ses_returned_after_a_create")
	stopped := false
	s.restarting.deps.consumers.consumers.SetDeleteAnswerFault(func(string) error {
		if !stopped {
			stopped = true
			s.other.deregister(t, s.id, "")
		}
		return nil
	})
	s.restart(testwait.Context(t))
	if !stopped {
		t.Fatalf("control: the restart of %s sent no delete", s.id)
	}
	s.requireRestartedLater(t)
	s.other.subscribe(t, s.returnsAt(t, s.asked))
	s.requireAsked(t)
}

func TestASessionWhoseCreateMeetsTheConsumerOfARestartStartsWhereItAsks(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, sessionID string
		unconfirmed     bool
	}{
		{name: "its registration confirms the consumer", sessionID: "ses_returned_beside_a_create"},
		{name: "its registration cannot confirm the consumer, and its next one asks for a later start", sessionID: "ses_returned_unconfirmed", unconfirmed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newSessionUnderARestart(t, row.sessionID)
			ctx := testwait.Context(t)
			remade := holdCreates(t, s.restarting.sessionConsumerRig, s.id, nil)
			restarted := make(chan struct{})
			go func() {
				defer close(restarted)
				s.restart(ctx)
			}()
			testwait.Receive(t, "the restart to send its create", remade.entered)
			s.other.deregister(t, s.id, "")
			returning := holdCreates(t, s.other, s.id, nil)
			answered := postAsync(s.other, "/v1/interests/subscribe", s.returnsAt(t, s.asked))
			testwait.Receive(t, "the returning session's registration to send its create", returning.entered)
			remade.let()
			testwait.Receive(t, "the restart to end", restarted)
			s.requireRestartedLater(t)

			delivery := s.other.deps.consumers
			if row.unconfirmed {
				delivery.beforeRepairPlan = func() {
					delivery.consumers.SetInfoFault(func(string) error { return errors.New("the consumer read faulted") })
				}
			}
			returning.let()
			if status := testwait.Receive(t, "the returning session's registration to answer", answered); status != http.StatusOK {
				t.Fatalf("the returning session's registration answered %d, want 200", status)
			}
			if row.unconfirmed {
				delivery.beforeRepairPlan = nil
				delivery.consumers.SetInfoFault(nil)
				next := s.other.subscribe(t, s.returnsAt(t, s.held))
				if slices.ContainsFunc(next.Warnings, func(warning string) bool { return strings.Contains(warning, "consumer create for") }) {
					t.Errorf("the next registration of %s warns %q, and no create failed", s.id, next.Warnings)
				}
			}
			if start := s.other.entry(t, s.id).ConsumerStart; start != s.asked {
				t.Errorf("the record of %s names the start %d, want %d", s.id, start, s.asked)
			}
			s.requireAsked(t)
		})
	}
}

func (rig *sessionConsumerRig) subscribeUnconfirmed(t *testing.T, body string) subscribeAnswer {
	t.Helper()
	delivery := rig.deps.consumers
	delivery.beforeRepairPlan = func() {
		delivery.consumers.SetInfoFault(func(string) error { return errors.New("the consumer read faulted") })
	}
	answer := rig.subscribe(t, body)
	delivery.beforeRepairPlan = nil
	delivery.consumers.SetInfoFault(nil)
	return answer
}

func (rig *sessionConsumerRig) subscribeRefusedACreate(t *testing.T, sessionID string) {
	t.Helper()
	consumers := rig.deps.consumers.consumers
	consumers.SetCreateFault(func(string) error { return errors.New("the hub refused the create in this test") })
	rig.refusedSubscribe(t, consumerRegistration(sessionID, "epoch-1"))
	consumers.SetCreateFault(nil)
}

func TestAStartToldAtOneListenerEndsWhenTheSessionStopsAtAnother(t *testing.T) {
	t.Parallel()
	for _, first := range []struct {
		name, sessionID string
		registers       func(t *testing.T, here *sessionConsumerRig, sessionID string)
	}{
		{"control: a registration that confirmed its consumer", "ses_told_confirmed", func(t *testing.T, here *sessionConsumerRig, sessionID string) {
			here.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
		}},
		{"a registration that could not confirm its consumer", "ses_told_unconfirmed", func(t *testing.T, here *sessionConsumerRig, sessionID string) {
			here.subscribeUnconfirmed(t, consumerRegistration(sessionID, "epoch-1"))
		}},
		{"a registration whose create failed after its answer", "ses_told_create_failed", func(t *testing.T, here *sessionConsumerRig, sessionID string) {
			here.subscribeBeforeItsCreateFails(t, sessionID, consumerRegistration(sessionID, "epoch-1"))
		}},
		{"a refused registration after one whose create failed", "ses_told_refused", func(t *testing.T, here *sessionConsumerRig, sessionID string) {
			here.subscribeBeforeItsCreateFails(t, sessionID, consumerRegistration(sessionID, "epoch-1"))
			here.subscribeRefusedACreate(t, sessionID)
		}},
	} {
		for _, returned := range []bool{true, false} {
			name, sessionID := first.name+", and the session stopped elsewhere", first.sessionID+"_stopped"
			if returned {
				name, sessionID = first.name+", and the session returned elsewhere", first.sessionID+"_returned"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				url := testnats.URL(t)
				client := relayRigClient(t, url)
				here := newSessionConsumerRigWithConnectionsAt(t, client, url, url, nil, nil, time.Now)
				there := newSessionConsumerRigWithConnectionsAt(t, client, url, url, nil, nil, time.Now)
				agent := contracts.LegacyAgentSubject(sessionID)
				here.store(t, contracts.LegacyAgentSubject(sessionID+"_bystander"))
				first.registers(t, here, sessionID)

				there.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
				const confirmed = 3
				var last uint64
				for range confirmed {
					last = there.store(t, agent)
				}
				there.settle(t, sessionID, confirmed)
				awaitAckState(t, there.consumers, sessionID, 0, last)
				awaitSessionConsumerStored(t, there.harness.client.Conn, sessionID)
				there.deregister(t, sessionID, "")

				back := consumerRegistration(sessionID, "epoch-3")
				if returned {
					back = consumerResumeRegistration(sessionID, "epoch-3", here.streamID(t), last)
					there.subscribe(t, consumerResumeRegistration(sessionID, "epoch-2", there.streamID(t), last))
					if start := there.startSeq(t, sessionID); start != last+1 {
						t.Fatalf("control: the consumer of %s starts at %d at the other listener, want %d", sessionID, start, last+1)
					}
					awaitSessionConsumerStored(t, there.harness.client.Conn, sessionID)
				}
				here.subscribe(t, back)
				if start := here.startSeq(t, sessionID); start != last+1 {
					t.Errorf("the consumer of %s starts at %d, want %d, after the last message that the session confirmed at the other listener", sessionID, start, last+1)
				}
			})
		}
	}
}

func TestAStartToldAtOneListenerSkipsNoMessageThatTheSessionAskedForAtAnother(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_told_later"
	url := testnats.URL(t)
	client := relayRigClient(t, url)
	here := newSessionConsumerRigWithConnectionsAt(t, client, url, url, nil, nil, time.Now)
	there := newSessionConsumerRigWithConnectionsAt(t, client, url, url, nil, nil, time.Now)
	agent, streamID := contracts.LegacyAgentSubject(sessionID), here.streamID(t)
	before := here.store(t, contracts.LegacyAgentSubject(sessionID+"_bystander"))
	first, second, third := here.store(t, agent), here.store(t, agent), here.store(t, agent)
	here.subscribeUnconfirmed(t, consumerResumeRegistration(sessionID, "epoch-1", streamID, second))
	if start := here.startSeq(t, sessionID); start != third {
		t.Fatalf("control: the consumer of %s starts at %d, want %d", sessionID, start, third)
	}
	awaitSessionConsumerStored(t, there.harness.client.Conn, sessionID)
	there.deregister(t, sessionID, "")

	there.subscribe(t, consumerResumeRegistration(sessionID, "epoch-2", streamID, before))
	there.settle(t, sessionID, 1)
	awaitAckState(t, there.consumers, sessionID, 0, first)
	awaitSessionConsumerStored(t, there.harness.client.Conn, sessionID)
	there.deregister(t, sessionID, "")

	here.subscribe(t, consumerRegistration(sessionID, "epoch-3"))
	if start := here.startSeq(t, sessionID); start != second {
		t.Errorf("the consumer of %s starts at %d, want %d, after the one message that the session confirmed at the other listener", sessionID, start, second)
	}
}

func TestAStartThatWasToldOutlivesARefusedRegistration(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, sessionID string
		elsewhere       bool
	}{
		{name: "the session comes back to the listener that told it", sessionID: "ses_told_then_refused"},
		{name: "the session comes back to the listener that refused it", sessionID: "ses_told_then_refused_elsewhere", elsewhere: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			sessionID, url := row.sessionID, testnats.URL(t)
			client := relayRigClient(t, url)
			here := newSessionConsumerRigWithConnectionsAt(t, client, url, url, nil, nil, time.Now)
			there := newSessionConsumerRigWithConnectionsAt(t, client, url, url, nil, nil, time.Now)
			before := here.store(t, contracts.LegacyAgentSubject(sessionID+"_bystander"))
			told := here.store(t, contracts.LegacyAgentSubject(sessionID+"_bystander"))
			own := here.store(t, contracts.LegacyAgentSubject(sessionID))
			answer := here.subscribeBeforeItsCreateFails(t, sessionID, consumerResumeRegistration(sessionID, "epoch-1", here.streamID(t), before))
			if start := answer.Delivery.ConsumerStart; start != told || told >= own {
				t.Fatalf("control: the registration of %s was told the start %d, want %d, before the session's own first message at %d", sessionID, start, told, own)
			}
			there.subscribeRefusedACreate(t, sessionID)

			back := here
			if row.elsewhere {
				back = there
			}
			back.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
			if start := back.startSeq(t, sessionID); start != told {
				t.Errorf("the consumer of %s starts at %d, want %d, the start that the session was told", sessionID, start, told)
			}
		})
	}
}

func TestARegistrationKeepsTheStartThatAnotherListenerToldDuringIt(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_told_meanwhile"
	url := testnats.URL(t)
	client := relayRigClient(t, url)
	here := newSessionConsumerRigWithConnectionsAt(t, client, url, url, nil, nil, time.Now)
	there := newSessionConsumerRigWithConnectionsAt(t, client, url, url, nil, nil, time.Now)
	told := here.store(t, contracts.LegacyAgentSubject(sessionID+"_bystander"))
	here.store(t, contracts.LegacyAgentSubject(sessionID))
	here.deps.consumers.beforeRepairPlan = func() { awaitSessionConsumerStored(t, here.harness.client.Conn, sessionID) }
	wrote := false
	here.deps.consumers.afterRegisterFilter = func() {
		if wrote {
			return
		}
		wrote = true
		entry := session.SessionEntry{MachineID: "another-listener", AdmissionToken: session.NewAdmissionToken("", ""), Delivery: session.DeliveryConsumer, ConsumerStart: told, Projects: []string{}}
		entry.MarkConsumerUnconfirmed()
		if err := there.harness.sessions.Put(sessionID, entry); err != nil {
			t.Errorf("write the other listener's registration of %s: %v", sessionID, err)
		}
	}
	answer := here.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	if !wrote {
		t.Fatalf("control: nothing was written during the registration of %s", sessionID)
	}
	if start := answer.Delivery.ConsumerStart; start != told {
		t.Errorf("the registration of %s was told the start %d, want %d, as the other listener told it", sessionID, start, told)
	}
	if promised := here.entry(t, sessionID).PromisedStart(); promised != told {
		t.Errorf("the record of %s promises the start %d, want %d", sessionID, promised, told)
	}
	if start := here.startSeq(t, sessionID); start != told {
		t.Errorf("the consumer of %s starts at %d, want %d, the start that the other listener told the session", sessionID, start, told)
	}
}

func TestARecordOfAnEarlierBuildStartsNoConsumerAtItsStart(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, sessionID string
		earlier         func(*session.SessionEntry)
		promises        bool
	}{
		{"control: this build wrote it", "ses_record_of_this_build", func(*session.SessionEntry) {}, true},
		{"it holds no mark", "ses_record_with_no_mark", func(entry *session.SessionEntry) { entry.ConsumerUnconfirmed = "" }, false},
		{"it carries the mark of the registration that it replaced", "ses_record_with_an_old_mark", func(entry *session.SessionEntry) { entry.AdmissionToken = session.NewAdmissionToken("", "") }, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSessionConsumerRig(t)
			old := rig.store(t, contracts.LegacyAgentSubject(row.sessionID))
			confirmed := rig.store(t, contracts.LegacyAgentSubject(row.sessionID))
			next := rig.store(t, contracts.LegacyAgentSubject(row.sessionID))
			entry := session.SessionEntry{MachineID: "another-listener", AdmissionToken: session.NewAdmissionToken("", ""), Delivery: session.DeliveryConsumer, ConsumerStart: old, Projects: []string{}}
			entry.MarkConsumerUnconfirmed()
			row.earlier(&entry)
			if err := rig.harness.sessions.Put(row.sessionID, entry); err != nil {
				t.Fatalf("write the record of %s: %v", row.sessionID, err)
			}
			want := next
			if row.promises {
				want = old
			}
			rig.subscribe(t, consumerResumeRegistration(row.sessionID, "epoch-1", rig.streamID(t), confirmed))
			if start := rig.startSeq(t, row.sessionID); start != want {
				t.Errorf("the consumer of %s starts at %d, want %d", row.sessionID, start, want)
			}
		})
	}
}
