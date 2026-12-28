package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/nats-io/nats.go"
)

func TestAConfirmKeepsTheTopicARegistrationOnAnotherListenerAddedUnderItsRead(t *testing.T) {
	t.Parallel()
	a := newSessionConsumerRig(t)
	b := newSessionConsumerRig(t)
	const sessionID = "ses_confirm_fence"
	const kept = "notifications.dispatch.issue.CONFIRMFENCEKEPT.>"
	const added = "notifications.dispatch.issue.CONFIRMFENCEADD.>"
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
	a.deps.consumers.beforeRepairPlan = func() {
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

	requireFilters(t, a, sessionID, kept, added)
	b.store(t, "notifications.dispatch.issue.CONFIRMFENCEADD.comment")
	b.awaitPending(t, sessionID, 1)
}

func TestARestoreKeepsTheTopicARegistrationAddedUnderItsRead(t *testing.T) {
	t.Parallel()
	registering := newSessionConsumerRig(t)
	deleting := newSessionConsumerRig(t)
	const sessionID = "ses_restore_fence"
	const kept = "notifications.dispatch.issue.RESTOREFENCEKEPT.>"
	const added = "notifications.dispatch.issue.RESTOREFENCEADD.>"
	registering.subscribe(t, consumerRegistration(sessionID, "epoch-1", kept))

	ctx := testwait.Context(t)
	registering.subscribe(t, consumerRegistration(sessionID, "epoch-2", kept))
	registered, err := registering.harness.sessions.Refresh(ctx, sessionID)
	if err != nil {
		t.Fatalf("read the record of %s: %v", sessionID, err)
	}
	if err := deleting.deps.sessions.Delete(ctx, sessionID); err != nil {
		t.Fatalf("delete the record of %s: %v", sessionID, err)
	}
	freezeRegistrationBudgets(registering.deps, deleting.deps)
	raceTheDeleteWithARegistration(t, deleting.deps.consumers, func() {
		if err := registering.harness.sessions.Put(sessionID, registered); err != nil {
			t.Errorf("the entry write that raced the delete of %s: %v", sessionID, err)
		}
	})

	var once sync.Once
	deleting.deps.consumers.afterRepairPlan = func() {
		once.Do(func() {
			registering.subscribe(t, consumerRegistration(sessionID, "epoch-2", kept, added))
		})
	}
	if !deleting.deps.consumers.deleteConsumer(ctx, deleting.deps, sessionID, nil) {
		t.Fatalf("the delete of %s's consumer reported it standing; want it gone, the bucket holding no record when the delete read it", sessionID)
	}
	deleting.deps.consumers.afterRepairPlan = nil

	requireFilters(t, registering, sessionID, kept, added)
	registering.store(t, "notifications.dispatch.issue.RESTOREFENCEADD.comment")
	registering.awaitPending(t, sessionID, 1)
}

func TestARefollowKeepsTheTopicARegistrationOnAnotherListenerAddedUnderItsRead(t *testing.T) {
	t.Parallel()
	a := newSessionConsumerRig(t)
	b := newSessionConsumerRig(t)
	const sessionID = "ses_refollow_fence"
	const kept = "notifications.dispatch.issue.REFOLLOWFENCEKEPT.>"
	const dropped = "notifications.dispatch.issue.REFOLLOWFENCEDROP.>"
	const added = "notifications.dispatch.issue.REFOLLOWFENCEADD.>"
	a.subscribe(t, consumerRegistration(sessionID, "epoch-1", kept, dropped))
	freezeRegistrationBudgets(a.deps, b.deps)

	unlock := sync.OnceFunc(a.deps.consumers.locks.lock(sessionID))
	defer unlock()
	answered := postAsync(a, "/v1/interests/unsubscribe", `{"session_id":"`+sessionID+`","topics":["`+dropped+`"]}`)
	awaitLockUsers(t, &a.deps.consumers.locks, sessionID, 2)
	a.harness.registry.StopWatch()

	answer := b.subscribe(t, consumerRegistration(sessionID, "epoch-1", kept, added))
	if answer.Delivery == nil || answer.Delivery.Mode != deliveryModeConsumer {
		t.Fatalf("the registration on the other listener answered delivery %+v, want mode %s", answer.Delivery, deliveryModeConsumer)
	}
	requireFilters(t, b, sessionID, kept, added)
	row, _, err := b.harness.registry.RefreshAt(context.Background(), sessionID)
	if err != nil || !slices.Contains(row.Topics, added) {
		t.Fatalf("the bucket's row is %+v (%v), want %s among its topics: the registration above was answered 200 for it", row, err, added)
	}

	unlock()
	if status := testwait.Receive(t, "the unsubscribe to answer", answered); status != http.StatusOK {
		t.Fatalf("the unsubscribe answered %d, want 200", status)
	}
	requireFilters(t, b, sessionID, kept, added)
	b.store(t, "notifications.dispatch.issue.REFOLLOWFENCEADD.comment")
	b.awaitPending(t, sessionID, 1)
}

func TestARefollowKeepsTheTopicStoredBeforeItsReadWhereTheFenceReadsNoFurther(t *testing.T) {
	t.Parallel()
	a := newSessionConsumerRig(t)
	b := newSessionConsumerRig(t)
	const sessionID = "ses_refollow_unjudged"
	const kept = "notifications.dispatch.issue.REFOLLOWUNJUDGEDKEPT.>"
	const dropped = "notifications.dispatch.issue.REFOLLOWUNJUDGEDDROP.>"
	const added = "notifications.dispatch.issue.REFOLLOWUNJUDGEDADD.>"
	a.subscribe(t, consumerRegistration(sessionID, "epoch-1", kept, dropped))
	freezeRegistrationBudgets(a.deps, b.deps)

	unlock := sync.OnceFunc(a.deps.consumers.locks.lock(sessionID))
	defer unlock()
	answered := postAsync(a, "/v1/interests/unsubscribe", `{"session_id":"`+sessionID+`","topics":["`+dropped+`"]}`)
	awaitLockUsers(t, &a.deps.consumers.locks, sessionID, 2)
	a.harness.registry.StopWatch()

	b.subscribe(t, consumerRegistration(sessionID, "epoch-1", kept, added))
	requireFilters(t, b, sessionID, kept, added)
	row, newest, err := b.harness.registry.RefreshAt(context.Background(), sessionID)
	if err != nil || !slices.Contains(row.Topics, added) {
		t.Fatalf("the bucket's row is %+v (%v), want %s among its topics: the registration above was answered 200 for it", row, err, added)
	}

	var once sync.Once
	a.deps.consumers.afterStoredRowRead = func() {
		once.Do(a.harness.client.Close)
	}
	unlock()
	if status := testwait.Receive(t, "the unsubscribe to answer", answered); status != http.StatusOK {
		t.Fatalf("the unsubscribe answered %d, want 200", status)
	}
	a.deps.consumers.afterStoredRowRead = nil

	wrote := requireFenceReadFailureLogged(t, a, sessionID)
	requireKeptTheBucketsRow(t, b, sessionID, "refollow", wrote, newest,
		"notifications.dispatch.issue.REFOLLOWUNJUDGEDADD.comment", kept, added)
}

func TestARelayRestartKeepsTheTopicARegistrationOnAnotherListenerAddedUnderItsRead(t *testing.T) {
	t.Parallel()
	a := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	a.relays.clock = clocktest.New(time.Unix(0, 0))
	b := newSessionConsumerRig(t)
	const sessionID = "ses_restart_fence"
	const kept = "notifications.dispatch.issue.RESTARTFENCEKEPT.>"
	const added = "notifications.dispatch.issue.RESTARTFENCEADD.>"
	a.subscribe(t, consumerRegistration(sessionID, "epoch-1", kept))
	a.harness.registry.StopWatch()

	answer := b.subscribe(t, consumerRegistration(sessionID, "epoch-1", kept, added))
	if answer.Delivery == nil || answer.Delivery.Mode != deliveryModeConsumer {
		t.Fatalf("the registration on the other listener answered delivery %+v, want mode %s", answer.Delivery, deliveryModeConsumer)
	}
	requireFilters(t, b, sessionID, kept, added)

	ctx := testwait.Context(t)
	_, pull, outcome := a.relays.restart(ctx, &relayRun{sessionID: sessionID})
	if pull == nil {
		t.Fatalf("the restart of %s pulled nothing, outcome %v", sessionID, outcome)
	}
	pull.Stop()

	requireFilters(t, b, sessionID, kept, added)
	b.store(t, "notifications.dispatch.issue.RESTARTFENCEADD.comment")
	b.awaitHeld(t, sessionID, 1)
}

func TestARelayRestartKeepsTheTopicStoredBeforeItsReadWhereTheFenceReadsNoFurther(t *testing.T) {
	t.Parallel()
	a := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	a.relays.clock = clocktest.New(time.Unix(0, 0))
	b := newSessionConsumerRig(t)
	const sessionID = "ses_restart_unjudged"
	const kept = "notifications.dispatch.issue.RESTARTUNJUDGEDKEPT.>"
	const added = "notifications.dispatch.issue.RESTARTUNJUDGEDADD.>"
	a.subscribe(t, consumerRegistration(sessionID, "epoch-1", kept))
	a.harness.registry.StopWatch()

	b.subscribe(t, consumerRegistration(sessionID, "epoch-1", kept, added))
	requireFilters(t, b, sessionID, kept, added)
	row, newest, err := b.harness.registry.RefreshAt(context.Background(), sessionID)
	if err != nil || !slices.Contains(row.Topics, added) {
		t.Fatalf("the bucket's row is %+v (%v), want %s among its topics: the registration above was answered 200 for it", row, err, added)
	}

	var once sync.Once
	a.deps.consumers.afterStoredRowRead = func() {
		once.Do(a.harness.client.Close)
	}
	ctx := testwait.Context(t)
	_, pull, outcome := a.relays.restart(ctx, &relayRun{sessionID: sessionID})
	a.deps.consumers.afterStoredRowRead = nil
	if pull == nil {
		t.Fatalf("the restart of %s pulled nothing, outcome %v", sessionID, outcome)
	}
	pull.Stop()

	wrote := requireFenceReadFailureLogged(t, a.sessionConsumerRig, sessionID)
	requireKeptTheBucketsRow(t, b, sessionID, "restart", wrote, newest,
		"notifications.dispatch.issue.RESTARTUNJUDGEDADD.comment", kept, added)
}

func TestARefollowKeepsTheTopicARegistrationOnAnotherListenerStoredUnderItsWrite(t *testing.T) {
	t.Parallel()
	a := newSessionConsumerRig(t)
	b := newSessionConsumerRig(t)
	const sessionID = "ses_refollow_fence_write"
	const kept = "notifications.dispatch.issue.REFOLLOWWRITEKEPT.>"
	const dropped = "notifications.dispatch.issue.REFOLLOWWRITEDROP.>"
	const added = "notifications.dispatch.issue.REFOLLOWWRITEADD.>"
	a.subscribe(t, consumerRegistration(sessionID, "epoch-1", kept, dropped))
	freezeRegistrationBudgets(a.deps, b.deps)

	var once sync.Once
	a.deps.consumers.afterStoredRowRead = func() {
		once.Do(func() { b.subscribe(t, consumerRegistration(sessionID, "epoch-1", kept, added)) })
	}
	a.post(t, "/v1/interests/unsubscribe", `{"session_id":"`+sessionID+`","topics":["`+dropped+`"]}`)
	a.deps.consumers.afterStoredRowRead = nil

	requireFilters(t, b, sessionID, kept, added)
	b.store(t, "notifications.dispatch.issue.REFOLLOWWRITEADD.comment")
	b.awaitPending(t, sessionID, 1)
}

func TestARelayRestartKeepsTheTopicARegistrationOnAnotherListenerStoredUnderItsWrite(t *testing.T) {
	t.Parallel()
	a := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	a.relays.clock = clocktest.New(time.Unix(0, 0))
	b := newSessionConsumerRig(t)
	const sessionID = "ses_restart_fence_write"
	const kept = "notifications.dispatch.issue.RESTARTWRITEKEPT.>"
	const added = "notifications.dispatch.issue.RESTARTWRITEADD.>"
	a.subscribe(t, consumerRegistration(sessionID, "epoch-1", kept))
	freezeRegistrationBudgets(b.deps)

	var once sync.Once
	a.deps.consumers.afterStoredRowRead = func() {
		once.Do(func() { b.subscribe(t, consumerRegistration(sessionID, "epoch-1", kept, added)) })
	}
	ctx := testwait.Context(t)
	_, pull, outcome := a.relays.restart(ctx, &relayRun{sessionID: sessionID})
	a.deps.consumers.afterStoredRowRead = nil
	if pull == nil {
		t.Fatalf("the restart of %s pulled nothing, outcome %v", sessionID, outcome)
	}
	pull.Stop()

	requireFilters(t, b, sessionID, kept, added)
	b.store(t, "notifications.dispatch.issue.RESTARTWRITEADD.comment")
	b.awaitHeld(t, sessionID, 1)
}

func TestARepairWhoseConsumerCallAnsweredNothingTriesAgainOverTheRowThatMoved(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID = "ses_lost_answer_fence"
	const kept = "notifications.dispatch.issue.LOSTANSWERKEPT.>"
	const added = "notifications.dispatch.issue.LOSTANSWERADD.>"
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", kept))
	freezeRegistrationBudgets(rig.deps)

	var faulted sync.Once
	rig.deps.consumers.consumers.SetCreateFault(func(string) error {
		var answer error
		faulted.Do(func() { answer = context.DeadlineExceeded })
		return answer
	})
	t.Cleanup(func() { rig.deps.consumers.consumers.SetCreateFault(nil) })

	requireRestoreMakesACorrectivePass(t, rig, sessionID, added, nil)
	rig.deps.consumers.consumers.SetCreateFault(nil)

	requireFilters(t, rig, sessionID, kept, added)
	rig.store(t, "notifications.dispatch.issue.LOSTANSWERADD.comment")
	rig.awaitPending(t, sessionID, 1)
}

func TestAFenceWhoseRowStopsMovingEndsOnTheNewestRow(t *testing.T) {
	t.Parallel()
	a := newSessionConsumerRig(t)
	b := newSessionConsumerRig(t)
	const sessionID = "ses_fence_converges"
	const kept = "notifications.dispatch.issue.FENCEPASSKEPT.>"
	a.subscribe(t, consumerRegistration(sessionID, "epoch-1", kept))
	freezeRegistrationBudgets(a.deps, b.deps)

	topics, moves := []string{kept}, 0
	a.deps.consumers.afterRepairPlan = func() {
		if moves == filterFenceAttempts-1 {
			return
		}
		moves++
		topics = append(topics, fmt.Sprintf("notifications.dispatch.issue.FENCEPASS%d.>", moves))
		b.subscribe(t, consumerRegistration(sessionID, "epoch-1", topics...))
	}
	a.subscribe(t, consumerRegistration(sessionID, "epoch-1", kept))
	a.deps.consumers.afterRepairPlan = nil

	if moves != filterFenceAttempts-1 {
		t.Fatalf("the row moved under %d of the repair's passes, want %d, one short of the fence's own", moves, filterFenceAttempts-1)
	}
	requireFilters(t, a, sessionID, topics...)
	if logs := a.harness.logs.String(); strings.Contains(logs, fenceExhaustionLine) {
		t.Errorf("a fence that ended on the newest row must report nothing left behind:\n%s", logs)
	}
	b.store(t, "notifications.dispatch.issue.FENCEPASS"+strconv.Itoa(moves)+".comment")
	b.awaitPending(t, sessionID, 1)
}

func TestAFenceOutOfPassesNamesBothRevisionsAndLeavesTheFilterToTheNextHeartbeat(t *testing.T) {
	t.Parallel()
	a := newSessionConsumerRig(t)
	b := newSessionConsumerRig(t)
	const sessionID = "ses_fence_exhausted"
	const kept = "notifications.dispatch.issue.FENCEOUTKEPT.>"
	a.subscribe(t, consumerRegistration(sessionID, "epoch-1", kept))
	freezeRegistrationBudgets(a.deps, b.deps)

	topics, passes := []string{kept}, 0
	a.deps.consumers.afterRepairPlan = func() {
		passes++
		topics = append(topics, fmt.Sprintf("notifications.dispatch.issue.FENCEOUT%d.>", passes))
		b.subscribe(t, consumerRegistration(sessionID, "epoch-1", topics...))
	}
	a.subscribe(t, consumerRegistration(sessionID, "epoch-1", kept))
	a.deps.consumers.afterRepairPlan = nil

	if passes != filterFenceAttempts {
		t.Fatalf("the repair made %d passes, want the %d the fence allows", passes, filterFenceAttempts)
	}
	requireFilters(t, a, sessionID, topics[:len(topics)-1]...)
	wrote, newest := requireFenceExhaustionLogged(t, a, sessionID)
	if newest <= wrote {
		t.Errorf("the line names revision %d written and %d newest, want a newest above it", wrote, newest)
	}

	a.subscribe(t, consumerRegistration(sessionID, "epoch-1", topics...))
	requireFilters(t, a, sessionID, topics...)
	b.store(t, "notifications.dispatch.issue.FENCEOUT"+strconv.Itoa(passes)+".comment")
	b.awaitPending(t, sessionID, 1)
}

func TestACorrectivePassThatFindsTheConsumerAsTheRowAsksReportsNothingLeftBehind(t *testing.T) {
	t.Parallel()
	a := newSessionConsumerRig(t)
	b := newSessionConsumerRig(t)
	const sessionID = "ses_fence_already"
	const kept = "notifications.dispatch.issue.FENCEALREADYKEPT.>"
	const added = "notifications.dispatch.issue.FENCEALREADYADD.>"
	a.subscribe(t, consumerRegistration(sessionID, "epoch-1", kept))
	freezeRegistrationBudgets(a.deps, b.deps)

	requireRestoreMakesACorrectivePass(t, a, sessionID, added, func() {
		b.subscribe(t, consumerRegistration(sessionID, "epoch-1", kept, added))
	})

	requireFilters(t, a, sessionID, kept, added)
	if logs := a.harness.logs.String(); strings.Contains(logs, fenceExhaustionLine) {
		t.Errorf("a fence whose corrective pass found the consumer as the newest row asks must report nothing left behind:\n%s", logs)
	}
	b.store(t, "notifications.dispatch.issue.FENCEALREADYADD.comment")
	b.awaitPending(t, sessionID, 1)
}

func TestACorrectivePassThatFindsTheRecordDeletedPromisesNoHeartbeat(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID = "ses_fence_record_gone"
	const kept = "notifications.dispatch.issue.FENCERECGONEKEPT.>"
	const added = "notifications.dispatch.issue.FENCERECGONEADD.>"
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", kept))
	freezeRegistrationBudgets(rig.deps)

	registered, _ := requireRestoreMakesACorrectivePass(t, rig, sessionID, added, func() {
		if err := rig.deps.sessions.Delete(context.Background(), sessionID); err != nil {
			t.Errorf("delete the record of %s under its own repair: %v", sessionID, err)
		}
	})

	if _, err := rig.deps.sessions.Refresh(context.Background(), sessionID); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("the bucket answers %v for %s's record, want no record at all: the corrective pass must find it deleted", err, sessionID)
	}
	if logs := rig.harness.logs.String(); strings.Contains(logs, fenceExhaustionLine) {
		t.Errorf("the repair of a session whose record is deleted left the filter to the session's next heartbeat; that session has none, and its consumer is being deleted:\n%s", logs)
	}

	reported := requireRepairRecordGoneLogged(t, rig, sessionID)
	if reported.Wrote != registered {
		t.Errorf("the line names revision %d as the one written from, want the %d the restore's own write was built from", reported.Wrote, registered)
	}
	if reported.After != repairAfterDelete {
		t.Errorf("the line names %q as what the repair follows, want %q: the delete whose restore left that filter", reported.After, repairAfterDelete)
	}
	requireFilters(t, rig, sessionID, kept)
}

func TestACorrectivePassThatPlansNothingNamesTheWindowTheWriteBeforeItLeft(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID = "ses_fence_plans_nothing"
	const kept = "notifications.dispatch.issue.FENCEPLANSNOTHINGKEPT.>"
	const added = "notifications.dispatch.issue.FENCEPLANSNOTHINGADD.>"
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", kept))
	freezeRegistrationBudgets(rig.deps)

	registered, movedTo := requireRestoreMakesACorrectivePass(t, rig, sessionID, added, func() {
		rig.harness.client.Close()
	})

	wrote, newest := requireFenceExhaustionLogged(t, rig, sessionID)
	if wrote != registered || newest != movedTo {
		t.Errorf("the line names revision %d written and %d newest, want the %d the first pass read and the %d stored under its write", wrote, newest, registered, movedTo)
	}
	requireFilters(t, rig, sessionID, kept)
}

func TestACorrectivePassThatFindsNoConsumerReportsNothingLeftBehind(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID = "ses_fence_consumer_gone"
	const kept = "notifications.dispatch.issue.FENCECONSGONEKEPT.>"
	const dropped = "notifications.dispatch.issue.FENCECONSGONEDROP.>"
	const added = "notifications.dispatch.issue.FENCECONSGONEADD.>"
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", kept, dropped))
	freezeRegistrationBudgets(rig.deps)

	passes := 0
	rig.deps.consumers.afterStoredRowRead = func() {
		passes++
		switch passes {
		case 1:
			if _, err := rig.harness.registry.Upsert(store.Interest{SessionID: sessionID, MachineID: "test-machine"}, []string{added}); err != nil {
				t.Errorf("store %s on the session's row: %v", added, err)
			}
		case 2:
			ctx := testwait.Context(t)
			if _, err := rig.consumers.Delete(ctx, sessionID, nil); err != nil {
				t.Errorf("delete the consumer of %s under its own refollow: %v", sessionID, err)
			}
		}
	}
	rig.post(t, "/v1/interests/unsubscribe", `{"session_id":"`+sessionID+`","topics":["`+dropped+`"]}`)
	rig.deps.consumers.afterStoredRowRead = nil

	if passes != 2 {
		t.Fatalf("the refollow made %d passes, want the write and the corrective pass over the row stored under it", passes)
	}
	if _, err := rig.consumers.Info(context.Background(), sessionID); !errors.Is(err, bus.ErrSessionConsumerNotFound) {
		t.Fatalf("the stream answers %v for %s's consumer, want none at all: the corrective pass must find the consumer gone", err, sessionID)
	}
	if logs := rig.harness.logs.String(); strings.Contains(logs, fenceExhaustionLine) {
		t.Errorf("a fence whose corrective pass found no consumer must report nothing left behind: no filter of its own stands anywhere:\n%s", logs)
	}
}

func TestACorrectivePassThatFindsTheRecordAskingForNoConsumerReportsNothingLeftBehind(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID = "ses_fence_core_record"
	const kept = "notifications.dispatch.issue.FENCECORERECKEPT.>"
	const added = "notifications.dispatch.issue.FENCECORERECADD.>"
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", kept))
	registered := rig.entry(t, sessionID)
	freezeRegistrationBudgets(rig.deps)

	requireRestoreMakesACorrectivePass(t, rig, sessionID, added, func() {
		onTheCorePath := registered
		onTheCorePath.Delivery, onTheCorePath.Epoch, onTheCorePath.ConsumerStart = "", "", 0
		if err := rig.deps.sessions.Put(sessionID, onTheCorePath); err != nil {
			t.Errorf("replace the record of %s with one that records no consumer delivery: %v", sessionID, err)
		}
	})

	entry, err := rig.deps.sessions.Refresh(context.Background(), sessionID)
	if err != nil || entry.Delivery == session.DeliveryConsumer {
		t.Fatalf("the bucket answers record %+v (%v) for %s, want one it holds that records no consumer delivery: that is what the corrective pass must find", entry, err, sessionID)
	}
	logs := rig.harness.logs.String()
	if strings.Contains(logs, repairRecordGoneLine) {
		t.Errorf("the repair of a session whose record asks for no consumer reported that session gone; the bucket holds its record, and what no record would cost - a filter standing on the consumer of a session nothing registers again - is not what this pass found:\n%s", logs)
	}
	if strings.Contains(logs, fenceExhaustionLine) {
		t.Errorf("a fence whose corrective pass found the record asking for no consumer must report nothing left behind: nothing delivers to that session, so no filter of this loop's is a window in it:\n%s", logs)
	}
	requireFilters(t, rig, sessionID, kept)
}

func TestAFenceWhoseBucketAnswersNoRowLeavesTheFilterItWroteOnALiveConsumer(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID = "ses_fence_row_gone"
	counted, held := heldMetrics(t, rig)
	const kept = "notifications.dispatch.issue.FENCEROWGONEKEPT.>"
	const dropped = "notifications.dispatch.issue.FENCEROWGONEDROP.>"
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", kept, dropped))
	freezeRegistrationBudgets(rig.deps)

	var once sync.Once
	rig.deps.consumers.afterStoredRowRead = func() {
		once.Do(func() {
			if err := interestBucket(t, rig).Delete(sessionID); err != nil {
				t.Errorf("delete %s's interest row under the refollow's write: %v", sessionID, err)
			}
		})
	}
	rig.post(t, "/v1/interests/unsubscribe", `{"session_id":"`+sessionID+`","topics":["`+dropped+`"]}`)
	rig.deps.consumers.afterStoredRowRead = nil

	if _, _, err := rig.harness.registry.RefreshAt(context.Background(), sessionID); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("the bucket answers %v for %s's row, want no row at all: the fence judged its write against a row the delete left", err, sessionID)
	}
	requireFilters(t, rig, sessionID, kept)
	if got := counted(filterAfterUnsubscribe, rowAbsent); got != 0 {
		t.Errorf("the non-strict refollow counted %d holds after its landed write, want 0", got)
	}
	if got := held(); got != 0 {
		t.Errorf("the non-strict refollow serves %d held sessions, want 0", got)
	}
	rig.store(t, "notifications.dispatch.issue.FENCEROWGONEKEPT.comment")
	rig.awaitPending(t, sessionID, 1)
}

// The relay restart's settle judges a missing answer of its read after a write from the leaders,
// on whichever pass that read follows (holdForMissingRow). Here a newer row lands under every
// pass's write, so the loop passes again, until the read after the last pass answers a row this
// build cannot decode: the settle holds there, logging and counting the hold, rather than running
// out of passes on the line of a newer row, after which the restart pulled under the filter of the
// row before it. The write below stands for the restart's passes and stores the row each read
// after it answers.
func TestASettleWhoseLastReadIsARowItCannotDecodeHolds(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	counted, held := heldMetrics(t, rig)
	const sessionID = "ses_fence_last_undecodable"
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", "notifications.team.lastundecodable.all"))
	ctx := testwait.Context(t)
	passes := 0
	leaders := rig.deps.consumers.leaderRow(rig.harness.registry, rig.deps.sessions, sessionID, filterAfterRestart)
	err := rig.deps.consumers.fenceFilterWrite(ctx, rig.harness.registry, sessionID, filterAfterRestart, leaders, func() (uint64, filterWriteOutcome) {
		passes++
		_, wrote, err := rig.harness.registry.RefreshAt(ctx, sessionID)
		if err != nil {
			t.Fatalf("read %s's row before pass %d: %v", sessionID, passes, err)
		}
		if passes < filterFenceAttempts {
			_, err = rig.harness.registry.Upsert(store.Interest{SessionID: sessionID}, []string{fmt.Sprintf("notifications.team.lastundecodable%d.all", passes)})
		} else {
			_, err = interestBucket(t, rig).Put(sessionID, []byte("{no interest row"))
		}
		if err != nil {
			t.Fatalf("store %s's row under pass %d: %v", sessionID, passes, err)
		}
		return wrote, filterWriteLanded
	})
	if !errors.Is(err, errFilterHeld) {
		t.Fatalf("the settle whose last read answered a row it cannot decode ended on %v, want %v, on which the restart pulls nothing", err, errFilterHeld)
	}
	if passes != filterFenceAttempts {
		t.Errorf("the settle made %d passes, want all %d before the read that held it", passes, filterFenceAttempts)
	}
	if lines := linesIn(rig.harness.logs.String(), fenceExhaustionLine, map[string]any{"session_id": sessionID}); len(lines) != 0 {
		t.Errorf("the settle logged a filter left on an older interest row for %s, whose bucket holds a row it cannot decode:\n%s", sessionID, rig.harness.logs.String())
	}
	if got := counted(filterAfterRestart, rowUndecodable); got != 1 {
		t.Errorf("the held-rebuild count for writer %q and cause %q is %d, want 1", filterAfterRestart, rowUndecodable, got)
	}
	if got := held(); got != 1 {
		t.Errorf("the listener serves %d sessions held after the settle, want 1", got)
	}
	requireHeldLine(t, rig, sessionID, filterAfterRestart, rowUndecodable)
}

// A restore whose corrective pass finds the session's row lost holds, and logs the hold's line and
// no line of a newer row: the bucket holds none. The repair's first write landed, a row stored
// under it sent the fence round again, and the row was lost before the corrective pass read it.
func TestARestoreWhoseCorrectivePassFindsTheRowLostLogsNoNewerRow(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID = "ses_restore_corrective_lost"
	const kept = "notifications.dispatch.issue.RESTORELOSTKEPT.>"
	const added = "notifications.dispatch.issue.RESTORELOSTADD.>"
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", kept))
	freezeRegistrationBudgets(rig.deps)

	requireRestoreMakesACorrectivePass(t, rig, sessionID, added, func() {
		if err := interestBucket(t, rig).Delete(sessionID); err != nil {
			t.Errorf("delete %s's interest row under the corrective pass: %v", sessionID, err)
		}
	})
	if lines := linesIn(rig.harness.logs.String(), fenceExhaustionLine, map[string]any{"session_id": sessionID}); len(lines) != 0 {
		t.Errorf("the restore logged a filter left on an older interest row for %s, whose bucket holds none:\n%s", sessionID, rig.harness.logs.String())
	}
	requireHeldLine(t, rig, sessionID, repairWriter(repairAfterDelete), rowAbsent)
}

func TestAWriteThatLandedWhoseReadOfTheBucketFailsNamesTheSessionTheRevisionAndTheError(t *testing.T) {
	t.Parallel()
	a := newSessionConsumerRig(t)
	b := newSessionConsumerRig(t)
	const sessionID = "ses_fence_read_failed"
	const kept = "notifications.dispatch.issue.FENCEREADKEPT.>"
	const dropped = "notifications.dispatch.issue.FENCEREADDROP.>"
	const added = "notifications.dispatch.issue.FENCEREADADD.>"
	a.subscribe(t, consumerRegistration(sessionID, "epoch-1", kept, dropped))
	freezeRegistrationBudgets(a.deps, b.deps)

	var once sync.Once
	a.deps.consumers.afterStoredRowRead = func() {
		once.Do(func() {
			b.subscribe(t, consumerRegistration(sessionID, "epoch-1", kept, added))
			a.harness.client.Close()
		})
	}
	a.post(t, "/v1/interests/unsubscribe", `{"session_id":"`+sessionID+`","topics":["`+dropped+`"]}`)
	a.deps.consumers.afterStoredRowRead = nil

	requireFilters(t, b, sessionID, kept)
	wrote := requireFenceReadFailureLogged(t, a, sessionID)
	row, newest, err := b.harness.registry.RefreshAt(context.Background(), sessionID)
	if err != nil || !slices.Contains(row.Topics, added) {
		t.Fatalf("the bucket's row is %+v (%v), want %s among its topics: the registration above was answered 200 for it", row, err, added)
	}
	if wrote == 0 || wrote >= newest {
		t.Errorf("the line names revision %d as the one written from, want one above 0 and below the %d the bucket holds now", wrote, newest)
	}
}

const fenceExhaustionLine = "session consumer filter left on an older interest row than the bucket holds; the session's next heartbeat sets it"

func requireFenceExhaustionLogged(t *testing.T, rig *sessionConsumerRig, sessionID string) (uint64, uint64) {
	t.Helper()
	reported := requireFilterLineLogged(t, rig, sessionID, fenceExhaustionLine,
		"the fence left "+sessionID+" on an older row")
	return reported.Wrote, reported.Newest
}

const fenceReadFailureLine = "session consumer filter written and left unjudged: the interest row could not be read again; the session's next heartbeat sets it"

func requireFenceReadFailureLogged(t *testing.T, rig *sessionConsumerRig, sessionID string) uint64 {
	t.Helper()
	reported := requireFilterLineLogged(t, rig, sessionID, fenceReadFailureLine,
		"the fence could not read the bucket after "+sessionID+"'s write")
	if reported.Error == "" {
		t.Errorf("the line names no failure, and the read's failure is what says why the fence judged nothing")
	}
	return reported.Wrote
}

const repairRecordGoneLine = "listener left the filter of an older interest row on the consumer of a session the bucket holds no record for; the session is gone, so no heartbeat sets that filter and the consumer goes with the delete that took the record, or with the stream's inactive threshold"

func requireRepairRecordGoneLogged(t *testing.T, rig *sessionConsumerRig, sessionID string) loggedFilterLine {
	t.Helper()
	return requireFilterLineLogged(t, rig, sessionID, repairRecordGoneLine,
		"the repair of "+sessionID+" found the bucket holding no record of it")
}

type loggedFilterLine struct {
	SessionID string `json:"session_id"`
	After     string `json:"after"`
	Wrote     uint64 `json:"wrote_revision"`
	Newest    uint64 `json:"newest_revision"`
	Error     string `json:"error"`
}

func requireFilterLineLogged(t *testing.T, rig *sessionConsumerRig, sessionID, msg, did string) loggedFilterLine {
	t.Helper()
	logs := rig.harness.logs.String()
	for line := range strings.SplitSeq(logs, "\n") {
		if !strings.Contains(line, `"msg":"`+msg+`"`) {
			continue
		}
		var reported loggedFilterLine
		if err := json.Unmarshal([]byte(line), &reported); err != nil {
			t.Fatalf("decode the listener's line %s: %v", line, err)
		}
		if reported.SessionID == sessionID {
			return reported
		}
	}
	t.Fatalf("%s and logged nothing:\n%s", did, logs)
	return loggedFilterLine{}
}

func requireKeptTheBucketsRow(t *testing.T, rig *sessionConsumerRig, sessionID, writer string, wrote, newest uint64, message string, topics ...string) {
	t.Helper()
	if wrote != newest {
		t.Errorf("the %s wrote from revision %d, want the %d the bucket held when it read: the fence behind it read no further, so what stands is that write's own read, and a write built from this listener's cache names the row that cache holds", writer, wrote, newest)
	}
	requireFilters(t, rig, sessionID, topics...)
	rig.store(t, message)
	rig.awaitHeld(t, sessionID, 1)
}

func requireRestoreMakesACorrectivePass(t *testing.T, rig *sessionConsumerRig, sessionID, added string, underTheCorrectivePass func()) (uint64, uint64) {
	t.Helper()
	_, registered, err := rig.harness.registry.RefreshAt(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("read the revision of %s's row: %v", sessionID, err)
	}

	var moved sync.Once
	var movedTo uint64
	rig.deps.consumers.afterRepairPlan = func() {
		moved.Do(func() {
			if _, err := rig.harness.registry.Upsert(store.Interest{SessionID: sessionID, MachineID: "test-machine"}, []string{added}); err != nil {
				t.Errorf("store %s on the session's row: %v", added, err)
			}
			if _, movedTo, err = rig.harness.registry.RefreshAt(context.Background(), sessionID); err != nil {
				t.Errorf("read the revision the row moved to: %v", err)
			}
		})
	}
	ctx := testwait.Context(t)
	record, err := rig.harness.sessions.Refresh(ctx, sessionID)
	if err != nil {
		t.Fatalf("read the record of %s: %v", sessionID, err)
	}
	if err := rig.harness.sessions.Delete(ctx, sessionID); err != nil {
		t.Fatalf("delete the record of %s the delete below follows: %v", sessionID, err)
	}
	passes := 0
	rig.deps.consumers.beforeRepairPlan = func() {
		passes++
		if passes == 1 {
			if err := rig.harness.sessions.Put(sessionID, record); err != nil {
				t.Errorf("the entry write that raced the delete of %s: %v", sessionID, err)
			}
			return
		}
		if passes != 2 || underTheCorrectivePass == nil {
			return
		}
		underTheCorrectivePass()
	}

	if !rig.deps.consumers.deleteConsumer(ctx, rig.deps, sessionID, nil) {
		t.Fatalf("the delete of %s's consumer reported it standing; want it gone, the bucket holding no record when the delete read it", sessionID)
	}
	rig.deps.consumers.beforeRepairPlan, rig.deps.consumers.afterRepairPlan = nil, nil

	if passes != 2 {
		t.Fatalf("the restore made %d passes, want the write and the corrective pass over the row stored under it", passes)
	}
	return registered, movedTo
}

func freezeRegistrationBudgets(listeners ...*listenerDeps) {
	fake := clocktest.New(time.Unix(1, 0))
	for _, d := range listeners {
		d.clock, d.consumers.clock = fake, fake
	}
}
