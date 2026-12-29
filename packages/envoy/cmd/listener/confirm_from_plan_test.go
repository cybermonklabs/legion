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

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestConfirmFromPlanSettlesWhenNoWriterRaces registers a session on one listener, then
// registers it again. The second registration's confirmRegisteredFromPlan must set the
// consumer's filter from its plan. The consumer must filter on the registered topics and
// receive a stored message.
func TestConfirmFromPlanSettlesWhenNoWriterRaces(t *testing.T) {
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
// extended with a different topic by another writer (simulating a concurrent registration with
// changed interests on another listener). The beforeRepairPlan hook deletes the consumer and
// upserts a new topic into the interest row. Registry.Upsert merges the requested topics with
// the row's current topics, so the stored row holds both original and added after the hook.
// The consumer deletion makes Ensure create a new consumer (Created=true), so the closure
// returns filterWriteLanded and the fence reads storedTopics. The fence sees the new revision,
// calls the closure again (passed=true → filterWriteNotMade), and returns errFilterOlderRow.
// confirmRegisteredFromPlan falls to the full repairRegistered path, which reads the bucket
// and builds the filter from both topics. The key assertion: the consumer ends up filtering on
// every topic the bucket holds (original and added), not only the topics this registration
// planned (original alone).
func TestConfirmFromPlanHandlesConcurrentInterestChange(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID = "ses_plan_concurrent"
	const original = "notifications.dispatch.issue.PLANCONCURRENTORIGINAL.>"
	const added = "notifications.dispatch.issue.PLANCONCURRENTADDED.>"
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", original))
	freezeRegistrationBudgets(rig.deps)

	ctx := testwait.Context(t)
	var once sync.Once
	var passes atomic.Int32
	rig.deps.consumers.beforeRepairPlan = func() {
		passes.Add(1)
		once.Do(func() {
			// Delete the consumer so Ensure creates it rather than settling. Without the
			// deletion, Ensure sees the consumer already has the plan topics and returns
			// filterWriteSettled; the fence never reads storedTopics, so the row-moved
			// condition is never detected and the test counts only one pass.
			if _, _, err := rig.consumers.DeleteAnswered(ctx, sessionID, nil); err != nil {
				t.Errorf("delete the consumer of %s under the confirmation: %v", sessionID, err)
			}
			// Upsert merges: the stored row gets [original, added], and its revision
			// advances past the plan's. The fence detects the new revision.
			if _, err := rig.harness.registry.Upsert(store.Interest{SessionID: sessionID, MachineID: "test-machine"}, []string{added}); err != nil {
				t.Errorf("upsert an additional topic for %s under the confirmation: %v", sessionID, err)
			}
		})
	}

	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", original))
	rig.deps.consumers.beforeRepairPlan = nil

	if made := passes.Load(); made < 2 {
		t.Fatalf("confirmRegisteredFromPlan made %d passes, want at least 2: the first from plan data (Ensure created the consumer after the hook deleted it) and a second from full registeredTarget after the fence detected the row moved to the other writer's topics", made)
	}

	// The consumer must filter on both original and added: the full path's registeredTarget
	// reads the bucket, which holds the merged row [original, added]. The added topic in
	// the filter proves the full path read the bucket; without the full path the consumer
	// would keep only the plan's original topic.
	requireFilters(t, rig, sessionID, original, added)

	// Verify the consumer receives a message on the added topic.
	rig.store(t, "notifications.dispatch.issue.PLANCONCURRENTADDED.comment")
	rig.awaitPending(t, sessionID, 1)
}

// TestConfirmFromPlanUsesFullPathAfterLostConnection exercises a session whose delivery
// connection drops between storedRowFilter and Ensure in repairRegisteredFromPlan. The
// afterRepairPlan hook closes the delivery connection. Ensure fails with
// ErrRequestLostWithConnection (the SessionConsumers client uses lossAtOnce, so the error
// returns immediately without waiting for reconnect). relockAfterReconnect waits for the
// delivery client to open a new connection (ensureConnWithContext), then re-locks the session
// and loops with firstPass=false. The full repairRegistered path runs and confirms the
// consumer from bucket reads. The key assertion: passes >= 2, the second pass runs the full
// path. The negative control: without closing the delivery connection, Ensure settles and
// passes == 1.
func TestConfirmFromPlanUsesFullPathAfterLostConnection(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID = "ses_plan_reconnect"
	const topic = "notifications.dispatch.issue.PLANRECONNECT.>"
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", topic))
	freezeRegistrationBudgets(rig.deps)

	var passes atomic.Int32
	var closedOnce sync.Once
	rig.deps.consumers.beforeRepairPlan = func() {
		passes.Add(1)
	}
	rig.deps.consumers.afterRepairPlan = func() {
		closedOnce.Do(func() {
			// Close the delivery connection after storedRowFilter (which uses the
			// registry's main connection) but before Ensure (which uses the delivery
			// connection). The SessionConsumers client has lossAtOnce, so the next
			// request returns ErrRequestLostWithConnection immediately. The delivery
			// client's ensureConnWithContext then opens a new connection (the shared
			// NATS server is still up), and relockAfterReconnect resumes the loop.
			rig.deps.consumers.consumers.Connection().Close()
		})
	}

	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", topic))
	rig.deps.consumers.beforeRepairPlan = nil
	rig.deps.consumers.afterRepairPlan = nil

	if made := passes.Load(); made < 2 {
		t.Fatalf("confirmRegisteredFromPlan made %d passes, want at least 2: the first lost its delivery connection (afterRepairPlan closed it) and the second ran the full registeredTarget path after the reconnect", made)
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
// is replaced by itself (same topics, different revision) through a second Upsert in
// beforeRepairPlan. This simulates a concurrent registration on the same listener that wrote the
// same topics but incremented the revision. The hook also deletes the consumer so that Ensure
// creates it (Created=true), returning filterWriteLanded and triggering the fence to read
// storedTopics. The fence detects the row moved (new revision > plan revision), falls to full
// registeredTarget, and the consumer ends up settled through bucket reads. The key assertion:
// confirmRegisteredFromPlan does not wrongly skip the full path when the revision changed even
// though the topics are the same. The negative control: without the consumer deletion, Ensure
// settles (the consumer already has the right filter), the fence never checks, and passes == 1.
func TestConfirmFromPlanSessionReplacementRetainsRowRevision(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID = "ses_plan_selfrace"
	const topic = "notifications.dispatch.issue.PLANSELFRACE.>"
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", topic))
	freezeRegistrationBudgets(rig.deps)

	ctx := testwait.Context(t)
	var once sync.Once
	var passes atomic.Int32
	var replacedRevision uint64
	rig.deps.consumers.beforeRepairPlan = func() {
		passes.Add(1)
		once.Do(func() {
			// Delete the consumer so Ensure creates it rather than settling. Without the
			// deletion, Ensure sees the consumer already has the plan topics and returns
			// filterWriteSettled; the fence never reads storedTopics, so the revision
			// change is never detected and the test counts only one pass.
			if _, _, err := rig.consumers.DeleteAnswered(ctx, sessionID, nil); err != nil {
				t.Errorf("delete the consumer of %s under the confirmation: %v", sessionID, err)
			}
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
		t.Fatalf("confirmRegisteredFromPlan made %d passes, want at least 2: the first with the known revision (Ensure created the consumer after the hook deleted it) and a second after the fence found the revision moved to %d", made, replacedRevision)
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

// TestConfirmFromPlanDetectsRowChangeWhenEnsureSettles exercises a concurrent authoritative
// removal that changes the interest row while Ensure settles. The fence detects the row moved
// and falls through to the full path, which reads the bucket and updates the filter.
func TestConfirmFromPlanDetectsRowChangeWhenEnsureSettles(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID = "ses_plan_settled_detect"
	const topicA = "notifications.dispatch.issue.PLANSETTLEDA.>"
	const topicB = "notifications.dispatch.issue.PLANSETTLEDB.>"
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", topicA, topicB))
	freezeRegistrationBudgets(rig.deps)

	ctx := testwait.Context(t)
	var once sync.Once
	rig.deps.consumers.beforeRepairPlan = func() {
		once.Do(func() {
			if _, err := rig.harness.registry.Remove(ctx, sessionID, []string{topicB}, store.RoleReleaseAuthority{Force: true}, nil); err != nil {
				t.Errorf("remove topicB from %s's interest row: %v", sessionID, err)
			}
		})
	}

	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", topicA, topicB))
	rig.deps.consumers.beforeRepairPlan = nil

	// The authoritative row holds the built-in agent subject and topicA after the removal.
	row, _, err := rig.harness.registry.RefreshAt(ctx, sessionID)
	if err != nil {
		t.Fatalf("read the interest row of %s: %v", sessionID, err)
	}
	agentSubject := contracts.LegacyAgentSubject(sessionID)
	want := []string{agentSubject, topicA}
	got := slices.Clone(row.Topics)
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("interest row topics = %v, want %v: the Remove must have taken topicB out and the agent subject must remain", row.Topics, want)
	}
	if slices.Contains(row.Topics, topicB) {
		t.Fatalf("interest row still contains topicB %s after the Remove", topicB)
	}

	// The consumer's filter must match the row: topicA only.
	requireFilters(t, rig, sessionID, topicA)

	// A message on topicA is delivered.
	rig.store(t, "notifications.dispatch.issue.PLANSETTLEDA.comment")
	rig.awaitPending(t, sessionID, 1)

	// A message on topicB is not delivered. Store topicB then another topicA; only the
	// second topicA is pending. If the stale filter persisted, pending would reach 3.
	rig.store(t, "notifications.dispatch.issue.PLANSETTLEDB.comment")
	rig.store(t, "notifications.dispatch.issue.PLANSETTLEDA.update")
	rig.awaitPending(t, sessionID, 2)
}

// TestConfirmFromPlanRepairsConsumerDeletedByOrphanRaceWithCrossListener exercises the TOCTOU
// between RefreshFromLeader returning ErrKeyNotFound and DeleteAnswered. B registers with a
// distinct replacement topic. After the orphan delete, the post-delete leader read finds B's
// entry. The full path re-creates the consumer from B's row. The consumer's filter, the
// surviving entry's epoch, and delivery on B's replacement topic prove the recovery used B's
// registration, not stale data.
func TestConfirmFromPlanRepairsConsumerDeletedByOrphanRaceWithCrossListener(t *testing.T) {
	t.Parallel()
	a := newSessionConsumerRig(t)
	b := newSessionConsumerRig(t)
	const sessionID = "ses_plan_toctou"
	const topicA = "notifications.dispatch.issue.PLANTOCTOUA.>"
	const topicB = "notifications.dispatch.issue.PLANTOCTOUB.>"
	a.subscribe(t, consumerRegistration(sessionID, "epoch-A", topicA))
	freezeRegistrationBudgets(a.deps, b.deps)

	ctx := testwait.Context(t)

	var deleteHookRan atomic.Int32
	a.deps.consumers.beforeRepairPlan = func() {
		if deleteHookRan.Add(1) == 1 {
			if err := a.harness.sessions.Delete(ctx, sessionID); err != nil {
				t.Errorf("delete session entry of %s: %v", sessionID, err)
			}
			if _, _, err := a.consumers.DeleteAnswered(ctx, sessionID, nil); err != nil {
				t.Errorf("delete consumer of %s: %v", sessionID, err)
			}
		}
	}

	var guardReached atomic.Int32
	a.deps.consumers.beforeOrphanDelete = func() {
		guardReached.Add(1)
	}

	var faultFired atomic.Int32
	consumerName, _ := bus.SessionConsumerName(sessionID)
	a.deps.consumers.consumers.SetDeleteSendFault(func(consumer string) error {
		if consumer == consumerName && faultFired.Add(1) == 1 {
			b.subscribe(t, consumerRegistration(sessionID, "epoch-B", topicB))
		}
		return nil
	})

	a.subscribe(t, consumerRegistration(sessionID, "epoch-A", topicA))
	a.deps.consumers.beforeRepairPlan = nil
	a.deps.consumers.beforeOrphanDelete = nil
	a.deps.consumers.consumers.SetDeleteSendFault(nil)

	if deleteHookRan.Load() == 0 {
		t.Fatal("beforeRepairPlan hook was never called")
	}
	if guardReached.Load() == 0 {
		t.Fatal("beforeOrphanDelete hook was never called")
	}
	if faultFired.Load() == 0 {
		t.Fatal("deleteSendFault was never called")
	}

	// The consumer must exist with B's replacement topic in its filter.
	requireFilters(t, a, sessionID, topicA, topicB)

	// The surviving session entry must carry B's epoch.
	entry, err := a.harness.sessions.Refresh(ctx, sessionID)
	if err != nil {
		t.Fatalf("session entry of %s after the race: %v", sessionID, err)
	}
	if entry.Epoch != "epoch-B" {
		t.Fatalf("session entry epoch = %q, want %q: the surviving entry must be B's", entry.Epoch, "epoch-B")
	}

	// A message on B's replacement topic is delivered.
	a.store(t, "notifications.dispatch.issue.PLANTOCTOUB.comment")
	a.awaitPending(t, sessionID, 1)
}
