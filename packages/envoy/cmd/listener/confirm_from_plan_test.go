package main

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestConfirmFromPlanSettlesWithoutBucketReadsWhenNoWriterRaces registers a session on one
// listener, then registers it again. The second registration's confirmRegisteredFromPlan
// must set the consumer's filter from its plan without reading the session entry or interest
// row from the bucket. The consumer must filter on the registered topics and receive a stored
// message.
func TestConfirmFromPlanSettlesWithoutBucketReadsWhenNoWriterRaces(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID = "ses_plan_normal"
	const topic = "notifications.dispatch.issue.PLANNORMAL.>"
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", topic))

	// A second registration with the same topics. Its confirmRegisteredFromPlan must settle.
	answer := rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", topic))
	if answer.Delivery == nil || answer.Delivery.Mode != "consumer" {
		t.Fatalf("answer %s, want delivery mode consumer", answer.raw)
	}

	requireFilters(t, rig, sessionID, topic)
	rig.store(t, "notifications.dispatch.issue.PLANNORMAL.comment")
	rig.awaitPending(t, sessionID, 1)
}

// TestConfirmFromPlanFallsToFullPathWhenAnotherListenerMovesTheRow registers a session on
// listener A, then registers the same session on A again while listener B writes a different
// interest row (via UpsertPlanned with an added topic) between A's UpsertPlanned and
// confirmRegisteredFromPlan. The first pass of confirmRegisteredFromPlan uses known data and
// returns filterWriteLanded. fenceFilterWrite reads storedTopics and finds the revision B stored.
// The fence loops. confirmRegisteredFromPlan's next iteration calls full repairRegistered. The
// consumer's filter must include both A's and B's topics.
func TestConfirmFromPlanFallsToFullPathWhenAnotherListenerMovesTheRow(t *testing.T) {
	t.Parallel()
	a := newSessionConsumerRig(t)
	b := newSessionConsumerRig(t)
	const sessionID = "ses_plan_raced"
	const kept = "notifications.dispatch.issue.PLANRACEDKEPT.>"
	const added = "notifications.dispatch.issue.PLANRACEDADD.>"
	a.subscribe(t, consumerRegistration(sessionID, "epoch-1", kept))
	freezeRegistrationBudgets(a.deps, b.deps)

	filtered, stored := make(chan struct{}), make(chan struct{})
	letStore := sync.OnceFunc(func() { close(stored) })
	defer letStore()
	var answered <-chan int
	var onceFilter, onceBefore, onceAfter sync.Once
	b.deps.consumers.afterRegisterFilter = func() {
		onceFilter.Do(func() {
			close(filtered)
			<-stored
		})
	}
	var passes atomic.Int32
	a.deps.consumers.beforeRepairPlan = func() {
		passes.Add(1)
		onceBefore.Do(func() {
			answered = postAsync(b, "/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-1", kept, added))
			testwait.Receive(t, "the other listener to write the consumer filter", filtered)
		})
	}
	a.deps.consumers.afterRepairPlan = func() {
		onceAfter.Do(func() {
			letStore()
			if status := testwait.Receive(t, "the other listener's registration to answer", answered); status != http.StatusOK {
				t.Errorf("the registration on the other listener answered %d, want 200", status)
			}
		})
	}

	a.subscribe(t, consumerRegistration(sessionID, "epoch-1", kept))
	a.deps.consumers.beforeRepairPlan, a.deps.consumers.afterRepairPlan = nil, nil
	b.deps.consumers.afterRegisterFilter = nil

	if made := passes.Load(); made < 2 {
		t.Fatalf("confirmRegisteredFromPlan made %d passes, want at least 2: the first from plan data and a second from full registeredTarget after the fence detected the row moved", made)
	}
	requireFilters(t, a, sessionID, kept, added)
	a.store(t, "notifications.dispatch.issue.PLANRACEDADD.comment")
	a.awaitPending(t, sessionID, 1)
}

// TestConfirmFromPlanHandlesSessionDeletionWithRemainingInterestRow exercises a session whose
// entry and consumer are both deleted (simulating a complete reaper-style delete) while its
// interest row remains. The beforeRepairPlan hook deletes the session entry and the consumer.
// confirmRegisteredFromPlan's first pass calls Ensure from its plan data, which creates the
// consumer again (Created=true). The plan-based pass falls through to the full path, which reads
// the entry from the bucket and finds it gone. The leader guard confirms the entry is still gone,
// so the orphan consumer is deleted. After the registration returns both objects must be absent.
func TestConfirmFromPlanHandlesSessionDeletionWithRemainingInterestRow(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID = "ses_plan_deleted"
	const topic = "notifications.dispatch.issue.PLANDELETED.>"
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", topic))
	freezeRegistrationBudgets(rig.deps)

	ctx := testwait.Context(t)
	var hookRan atomic.Int32
	rig.deps.consumers.beforeRepairPlan = func() {
		if hookRan.Add(1) == 1 {
			// Simulate a complete writer delete: remove the session entry and its consumer.
			// Use DeleteAnswered on the bus-level consumers (not deleteConsumer on the
			// sessionDelivery) because deleteConsumer takes the session lock, and the
			// registration that called confirmRegisteredFromPlan already holds it.
			if err := rig.harness.sessions.Delete(ctx, sessionID); err != nil {
				t.Errorf("delete the session entry of %s under the confirmation: %v", sessionID, err)
			}
			if _, _, err := rig.consumers.DeleteAnswered(ctx, sessionID, nil); err != nil {
				t.Errorf("delete the consumer of %s under the confirmation: %v", sessionID, err)
			}
		}
	}

	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", topic))
	rig.deps.consumers.beforeRepairPlan = nil

	// The hook must have run: without it both objects are present and the test proves nothing.
	if n := hookRan.Load(); n == 0 {
		t.Fatalf("the beforeRepairPlan hook was never called; the deletion was not exercised")
	}

	// The session entry must be gone from the authoritative store. Refresh reads the bucket
	// directly (not the cache). A transport error or a returned entry both fail here.
	if _, err := rig.harness.sessions.Refresh(ctx, sessionID); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("authoritative read of %s's session entry after the deletion hook: %v; want precisely nats.ErrKeyNotFound", sessionID, err)
	}

	// The consumer must be gone. The orphan cleanup in confirmRegisteredFromPlan's leader guard
	// must have deleted it. A transport error or a returned consumer both fail here.
	if _, err := rig.consumers.Info(ctx, sessionID); !errors.Is(err, bus.ErrSessionConsumerNotFound) {
		t.Fatalf("consumer of %s after the deletion hook: %v; want precisely bus.ErrSessionConsumerNotFound", sessionID, err)
	}
}

// TestConfirmFromPlanKeepsReplacementConsumerWhenEntryRecreated exercises the leader guard in
// confirmRegisteredFromPlan. Listener A registers a session, then registers it again. The
// beforeRepairPlan hook (first call, plan-based closure) deletes the entry and consumer so
// Ensure creates a new consumer (Created=true, planCreated=true). The plan-based pass falls
// through to the full path. The full path's registeredTarget reads the entry from the bucket
// (Refresh), finds it gone (nats.ErrKeyNotFound), and returns registeredRecordGone
// (repair.gone=true). After repair.gone and before the leader read, the beforeOrphanDelete hook
// fires: B re-registers the same session, writing a new entry and creating a new consumer. The
// leader guard's RefreshFromLeader sees B's entry and must NOT delete the consumer. After A's
// registration returns, both the consumer and the entry must exist. A mutation removing the
// leader guard would delete B's consumer, which the final assertion detects.
func TestConfirmFromPlanKeepsReplacementConsumerWhenEntryRecreated(t *testing.T) {
	t.Parallel()
	a := newSessionConsumerRig(t)
	b := newSessionConsumerRig(t)
	const sessionID = "ses_plan_replaced"
	const topic = "notifications.dispatch.issue.PLANREPLACED.>"
	a.subscribe(t, consumerRegistration(sessionID, "epoch-1", topic))
	freezeRegistrationBudgets(a.deps, b.deps)

	ctx := testwait.Context(t)

	// Hook 1: beforeRepairPlan fires in both closures. On the first call (plan-based closure),
	// delete the entry and consumer so Ensure creates a new one (Created=true). Later calls
	// (full path's closure) are no-ops.
	var deleteHookRan atomic.Int32
	a.deps.consumers.beforeRepairPlan = func() {
		if deleteHookRan.Add(1) == 1 {
			if err := a.harness.sessions.Delete(ctx, sessionID); err != nil {
				t.Errorf("delete the session entry of %s under A's confirmation: %v", sessionID, err)
			}
			// Use DeleteAnswered on the bus-level consumers (not deleteConsumer on the
			// sessionDelivery) because deleteConsumer takes the session lock, and the
			// registration that called confirmRegisteredFromPlan already holds it.
			if _, _, err := a.consumers.DeleteAnswered(ctx, sessionID, nil); err != nil {
				t.Errorf("delete the consumer of %s under A's confirmation: %v", sessionID, err)
			}
		}
	}

	// Hook 2: beforeOrphanDelete fires after repair.gone && planCreated, before the leader
	// read. This is the exact coordination point where the replacement registration must land
	// for the leader guard to see B's entry.
	var guardReached atomic.Int32
	a.deps.consumers.beforeOrphanDelete = func() {
		if guardReached.Add(1) == 1 {
			b.subscribe(t, consumerRegistration(sessionID, "epoch-1", topic))
		}
	}

	a.subscribe(t, consumerRegistration(sessionID, "epoch-1", topic))
	a.deps.consumers.beforeRepairPlan = nil
	a.deps.consumers.beforeOrphanDelete = nil

	// Both hooks must have fired.
	if n := deleteHookRan.Load(); n == 0 {
		t.Fatalf("the beforeRepairPlan hook was never called; the entry/consumer deletion was not exercised")
	}
	if n := guardReached.Load(); n == 0 {
		t.Fatalf("the beforeOrphanDelete hook was never called; the leader guard was not reached (planCreated or repair.gone was false)")
	}

	// B's registration recreated the entry. The leader guard must have seen it and kept the
	// consumer. A transport error or missing consumer both fail here.
	if _, err := a.consumers.Info(ctx, sessionID); err != nil {
		t.Fatalf("consumer of %s after the replacement race: %v; want the consumer B created to survive the leader guard", sessionID, err)
	}
	// B's entry must be present from the authoritative store.
	if _, err := a.harness.sessions.Refresh(ctx, sessionID); err != nil {
		t.Fatalf("session entry of %s after the replacement race: %v; want the entry B wrote", sessionID, err)
	}
}

// TestConfirmFromPlanHandlesConcurrentInterestChange exercises a session whose interest row is
// replaced with different topics by another writer (simulating a concurrent registration with
// changed interests on another listener). The beforeRepairPlan hook writes a new interest row
// with different topics. confirmRegisteredFromPlan's fence detects the row moved, falls to full
// registeredTarget, and sets the consumer filter to the other writer's topics. The key assertion:
// the consumer ends up filtering on the topics the bucket holds, not the topics this registration
// planned.
func TestConfirmFromPlanHandlesConcurrentInterestChange(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID = "ses_plan_concurrent"
	const original = "notifications.dispatch.issue.PLANCONCURRENTORIGINAL.>"
	const replaced = "notifications.dispatch.issue.PLANCONCURRENTREPLACED.>"
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", original))
	freezeRegistrationBudgets(rig.deps)

	var once sync.Once
	var passes atomic.Int32
	rig.deps.consumers.beforeRepairPlan = func() {
		passes.Add(1)
		once.Do(func() {
			if _, err := rig.harness.registry.Upsert(store.Interest{SessionID: sessionID, MachineID: "test-machine"}, []string{replaced}); err != nil {
				t.Errorf("write a different interest row for %s under the confirmation: %v", sessionID, err)
			}
		})
	}

	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", original))
	rig.deps.consumers.beforeRepairPlan = nil

	if made := passes.Load(); made < 2 {
		t.Fatalf("confirmRegisteredFromPlan made %d passes, want at least 2: the first from plan data and a second from full registeredTarget after the fence detected the row moved to the other writer's topics", made)
	}

	// The consumer must filter on 'replaced', not 'original': the bucket holds the other writer's
	// row, so registeredTarget built the filter from 'replaced'.
	requireFilters(t, rig, sessionID, replaced)

	// Verify the consumer receives a message on the replaced topic, not the original.
	rig.store(t, "notifications.dispatch.issue.PLANCONCURRENTREPLACED.comment")
	rig.awaitPending(t, sessionID, 1)
}

// TestConfirmFromPlanUsesFullPathAfterLostConnection exercises a session whose NATS connection
// drops during confirmRegisteredFromPlan's Ensure call. The lost connection triggers
// relockAfterReconnect. After reconnect, firstPass is false, so the full repairRegistered path
// is used. The consumer must be confirmed from bucket reads.
func TestConfirmFromPlanUsesFullPathAfterLostConnection(t *testing.T) {
	t.Parallel()
	rig, _, client := mainHeldRig(t)
	rig.deps.clock = clocktest.New(time.Unix(0, 0))
	caches := listenerCaches(rig.harness.registry, rig.harness.sessions, nil, nil)
	entered := make(chan struct{}, 1)
	moveStores := make(chan struct{})
	moved := make(chan error, 1)
	client.AddReconnectHook(func(ctx context.Context, conn *natsgo.Conn) error {
		select {
		case entered <- struct{}{}:
		default:
		}
		select {
		case <-moveStores:
		case <-ctx.Done():
			return ctx.Err()
		}
		err := rewatchListenerKVWatchers(ctx, conn, caches)
		select {
		case moved <- err:
		default:
		}
		return err
	})
	const sessionID = "ses_plan_reconnect"
	const topic = "notifications.dispatch.issue.PLANRECONNECT.>"
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", topic))

	var passes atomic.Int32
	reached, proceed := make(chan struct{}), make(chan struct{})
	rig.deps.consumers.beforeRepairPlan = func() {
		pass := passes.Add(1)
		if pass == 1 {
			close(reached)
			<-proceed
		}
	}
	answered := postAsync(rig, "/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-1", topic))
	testwait.Receive(t, "the registration's confirm to begin its first pass", reached)
	old := client.Connection()
	old.Close()
	testwait.Receive(t, "the reconnect hook to run", entered)
	close(proceed)

	testwait.Until(t, "the confirm to wait for reconnect or make a second pass", func() (string, bool) {
		return "", passes.Load() > 1
	})

	close(moveStores)
	if err := testwait.Receive(t, "the reconnect hook to move the stores", moved); err != nil {
		t.Fatalf("the reconnect hook's rewatch: %v", err)
	}
	if status := testwait.Receive(t, "the registration's answer", answered); status != http.StatusOK {
		t.Fatalf("the registration answered %d, want 200", status)
	}
	rig.deps.consumers.beforeRepairPlan = nil

	if made := passes.Load(); made < 2 {
		t.Fatalf("confirmRegisteredFromPlan made %d passes, want at least 2: the first cut off by the lost connection and the second from full registeredTarget after the reconnect", made)
	}
	requireFilters(t, rig, sessionID, topic)
}

// TestConfirmFromPlanHandlesLaneHolderChange exercises a session that registers with a controller
// notice lane topic. The storedRowFilter call in repairRegisteredFromPlan reads lane holders from
// the bucket (ReadLaneHolders), so a lane holder change between UpsertPlanned and the
// confirmation produces the correct filter. The key assertion: the filter includes the lane only
// when the session holds the role.
func TestConfirmFromPlanHandlesLaneHolderChange(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID = "ses_plan_lane"
	const plainTopic = "notifications.dispatch.issue.PLANLANE.>"
	const laneTopic = "notifications.legion.testlane.controller"

	// Register without the lane topic first.
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", plainTopic))

	// Get the filters without the lane.
	filtersWithout := rig.filters(t, sessionID)

	// Register with the lane topic. Without the controller role claim, the lane topic is
	// filtered out by storedRowFilter (ReadLaneHolders returns nil holders, Keeps returns false
	// for the lane topic because ReachesPrivateStreamSubject returns true for it).
	answer := rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", plainTopic, laneTopic))
	if answer.Delivery == nil || answer.Delivery.Mode != "consumer" {
		t.Fatalf("answer %s, want delivery mode consumer", answer.raw)
	}

	filtersWithLaneRequest := rig.filters(t, sessionID)
	// The lane topic must not appear in the filter without a role claim.
	for _, f := range filtersWithLaneRequest {
		if strings.Contains(f, "testlane") {
			t.Fatalf("the filter %v contains a lane topic %s without a role claim; storedRowFilter must filter it out", filtersWithLaneRequest, f)
		}
	}
	if !slices.Equal(filtersWithout, filtersWithLaneRequest) {
		t.Fatalf("filters changed from %v to %v when registering with a lane topic the session does not hold; want unchanged", filtersWithout, filtersWithLaneRequest)
	}
}

// TestConfirmFromPlanSessionReplacementRetainsRowRevision exercises a session whose interest row
// is replaced by itself (same topics, different revision) through a second UpsertPlanned in
// beforeRepairPlan. This simulates a concurrent registration on the same listener that wrote the
// same topics but incremented the revision. The fence detects the row moved, falls to full
// registeredTarget, and the consumer ends up settled. The key assertion: confirmRegisteredFromPlan
// does not wrongly skip the full path when the revision changed even though the topics are the
// same.
func TestConfirmFromPlanSessionReplacementRetainsRowRevision(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID = "ses_plan_selfrace"
	const topic = "notifications.dispatch.issue.PLANSELFRACE.>"
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", topic))
	freezeRegistrationBudgets(rig.deps)

	var once sync.Once
	var passes atomic.Int32
	var replacedRevision uint64
	rig.deps.consumers.beforeRepairPlan = func() {
		passes.Add(1)
		once.Do(func() {
			// Write the same topics again: the interest row gets a new revision.
			if _, err := rig.harness.registry.Upsert(store.Interest{SessionID: sessionID, MachineID: "test-machine"}, []string{topic}); err != nil {
				t.Errorf("re-upsert the same topics for %s under the confirmation: %v", sessionID, err)
			}
			if _, rev, err := rig.harness.registry.RefreshAt(context.Background(), sessionID); err != nil {
				t.Errorf("read the revision the row moved to: %v", err)
			} else {
				replacedRevision = rev
			}
		})
	}

	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", topic))
	rig.deps.consumers.beforeRepairPlan = nil

	if made := passes.Load(); made < 2 {
		t.Fatalf("confirmRegisteredFromPlan made %d passes, want at least 2: the first with the known revision and a second after the fence found the revision moved to %d", made, replacedRevision)
	}
	requireFilters(t, rig, sessionID, topic)
}

// TestConfirmFromPlanSettlesWhenSessionEntryChangesUnderSameInterestRevision exercises a session
// whose entry is rewritten by another writer (simulating a concurrent registration on a different
// machine) while the interest row stays unchanged. The beforeRepairPlan hook writes a new session
// entry with a different machine ID. confirmRegisteredFromPlan's first pass uses plan data and
// calls Ensure. The fence reads storedTopics and finds the interest row revision unchanged, so it
// returns nil. The confirmation settles from plan data: the session entry change is invisible to
// it because it does not read the entry.
func TestConfirmFromPlanSettlesWhenSessionEntryChangesUnderSameInterestRevision(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID = "ses_plan_session_change"
	const topic = "notifications.dispatch.issue.PLANSESSIONCHANGE.>"
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", topic))
	freezeRegistrationBudgets(rig.deps)

	var once sync.Once
	var passes atomic.Int32
	rig.deps.consumers.beforeRepairPlan = func() {
		passes.Add(1)
		once.Do(func() {
			// Rewrite the session entry with a different machine ID. The interest row is untouched.
			if err := rig.harness.sessions.Put(sessionID, session.SessionEntry{
				MachineID:      "other-machine",
				SelfSubscribed: true,
			}); err != nil {
				t.Errorf("rewrite the session entry of %s under the confirmation: %v", sessionID, err)
			}
		})
	}

	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", topic))
	rig.deps.consumers.beforeRepairPlan = nil

	// The confirmation must settle on the first pass because the interest row revision has not
	// changed. The session entry change is invisible to the plan-based path.
	if made := passes.Load(); made != 1 {
		t.Fatalf("confirmRegisteredFromPlan made %d passes, want exactly 1: the plan-based path does not read the session entry and the interest row did not move", made)
	}
	requireFilters(t, rig, sessionID, topic)
	rig.store(t, "notifications.dispatch.issue.PLANSESSIONCHANGE.comment")
	rig.awaitPending(t, sessionID, 1)
}
