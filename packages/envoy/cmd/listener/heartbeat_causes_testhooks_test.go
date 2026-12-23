//go:build testhooks

package main

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func newAnotherTaskRow(t *testing.T, name string, cfg, second causeRigConfig, topics ...string) *anotherTaskRow {
	t.Helper()
	c := newHeartbeatCase(t, cfg)
	s := newCauseSession(t, "another_"+name, topics...)
	c.keep(t, s)
	b := newRewriteRigWith(t, c.url, false, false, second)
	testwait.Eventually(t, "the second listener's copies to hold the entry and the interest row of "+s.id, func() bool {
		_, err := b.harness.sessions.Get(s.id)
		_, cached := b.harness.registry.Cached(s.id)
		return err == nil && cached
	})
	r := &anotherTaskRow{causeCase: c, b: b, s: s, store: openSessionStore(t, c.url)}
	r.opened(t)
	return r
}

// TestACauseOnAnotherTaskReachesTheHeartbeatThroughARevision plants, on a second listener of the
// server (rig B), a cause for a session another listener answers (rig A, which holds its machine's
// durable binding): a claim of a role for the session, an unsubscribe, a clean stop and another
// principal's admission, each of which moves a revision rig A compares; and the causes that reach
// rig A only through B's rewrite of the session's entry (sessionRewrites) - a refollow through
// B's administrative route that finds no consumer while A's relay is paused on its receipt wait,
// and a repair after B's delete whose create of the consumer the server answers with an error or
// whose answer is lost. In each, A's next heartbeat takes the full path and leaves the consumer on
// the newest interest row, the heartbeat after takes the unchanged path, and B's
// envoy_session_consumer_repair_rewrites_total rises by each compare-and-swap B sent, which is one
// at least where the cause reaches A through the rewrite alone.
func TestACauseOnAnotherTaskReachesTheHeartbeatThroughARevision(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		run  func(t *testing.T)
	}{
		{"RoleClaimOnTheSecondListener", anotherTaskRoleClaim},
		{"UnsubscribeOnTheSecondListener", anotherTaskUnsubscribe},
		{"CleanStopOnTheSecondListener", anotherTaskCleanStop},
		{"AnotherPrincipalsAdmissionOnTheSecondListener", anotherTaskAdmission},
		{"AdministrativeRefollowFindsNoConsumer", anotherTaskAdminRefollow},
		{"DeleteRepairCreateAnsweredWithAnError", anotherTaskRepairError},
		{"DeleteRepairCreateAnswerLost", anotherTaskRepairUnanswered},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t)
		})
	}
}

func anotherTaskRoleClaim(t *testing.T) {
	const role = "another-task-role"
	r := newAnotherTaskRow(t, "claim", causeRigConfig{}, causeRigConfig{}, "notifications.team.another")
	causeClaim(t, r.b.causeRig, r.s, role)
	r.awaitCachedRow(t, r.s, "the claim's role topic", func(topics []string) bool {
		return slices.Contains(topics, contracts.RoleTopicPrefix+role)
	})
	// The claim's own write of the entry (PutClearingGap) is no rewrite: the window opens past it.
	r.opened(t)
	r.next(t, "a claim of a role for the session on the second listener", false, nil)
}

func anotherTaskUnsubscribe(t *testing.T) {
	const second = "notifications.team.another-second"
	r := newAnotherTaskRow(t, "unsubscribe", causeRigConfig{}, causeRigConfig{}, "notifications.team.another", second)
	r.b.postOK(t, "/v1/interests/unsubscribe", fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, r.s.id, second))
	r.awaitCachedRow(t, r.s, "the unsubscribe", func(topics []string) bool { return !slices.Contains(topics, second) })
	r.opened(t)
	r.next(t, "an unsubscribe on the second listener", false, nil)
}

func anotherTaskCleanStop(t *testing.T) {
	r := newAnotherTaskRow(t, "stop", causeRigConfig{}, causeRigConfig{}, "notifications.team.another")
	stopSession(t, r.b.mux, r.s.id, "")
	if !r.b.deps.consumers.deletes.wait(testwait.Context(t)) {
		t.Fatalf("the second listener's consumer delete after the clean stop of %s did not end", r.s.id)
	}
	testwait.Eventually(t, "A's copy to read the entry of "+r.s.id+" gone", func() bool {
		_, state := r.a.harness.sessions.Lookup(r.s.id)
		return state == session.Gone
	})
	r.opened(t)
	r.next(t, "a clean stop on the second listener", false, func() { awaitPulled(t, r.a.consumers, []string{r.s.id}) })
}

func anotherTaskAdmission(t *testing.T) {
	r := newAnotherTaskRow(t, "admission", causeRigConfig{}, causeRigConfig{}, "notifications.team.another")
	refused := r.s.body.with("delivery", map[string]any{"consumer": false})
	other := ciphertoken.Caller{Session: r.s.id, Service: "another-task-other"}
	if recorder := r.b.send(http.MethodPost, "/v1/interests/subscribe", r.s.encoded(t, refused), &other); recorder.Code != http.StatusConflict {
		t.Fatalf("the second listener answered another principal's registration %d %s; want it admitted and then refused 409", recorder.Code, recorder.Body.String())
	}
	requireCausePrincipalCleared(t, r.a.known, r.s)
	r.opened(t)
	r.next(t, "another principal's admission on the second listener", false, nil)
}

// anotherTaskAdminRefollow pauses A's relay on the receipt wait of a frame the session leaves
// unanswered, on a relay clock nothing moves past the pause, so A's relay pulls nothing and hears
// no delete; the server then loses the session's consumer, and B's administrative delete of the
// interest row refollows the consumer and finds none (storedFilterStep).
func anotherTaskAdminRefollow(t *testing.T) {
	relayClock := clocktest.New(time.Now())
	r := newAnotherTaskRow(t, "admin", causeRigConfig{relayClock: relayClock}, causeRigConfig{}, "notifications.team.another")
	var answering atomic.Bool
	standIn := startSessionStandIn(t, r.url, r.s.id, func(frame relayedFrame) []string {
		if answering.Load() {
			return answerDone(frame)
		}
		return nil
	})
	r.a.storeEvent(t, contracts.LegacyAgentSubject(r.s.id))
	standIn.receive(t, 1)
	relayClock.AwaitArmedAt(t, "the unanswered frame's receipt deadline", relayClock.Now().Add(relayReceiptWait))
	relayClock.Advance(relayReceiptWait)
	relayClock.AwaitArmedAt(t, "the paused relay's restart deadline", relayClock.Now().Add(relayPauseFirst))
	if err := r.js(t).DeleteConsumer(bus.Stream, r.s.consumer); err != nil {
		t.Fatalf("remove the consumer of %s: %v", r.s.id, err)
	}
	r.opened(t)
	if recorder := r.b.send(http.MethodDelete, "/v1/interests/"+r.s.id, "", nil); recorder.Code >= http.StatusMultipleChoices {
		t.Fatalf("the second listener's administrative delete of %s answered %d %s, want it to find no consumer and answer", r.s.id, recorder.Code, recorder.Body.String())
	}
	if _, err := r.a.consumers.Info(testwait.Context(t), r.s.id); !errors.Is(err, bus.ErrSessionConsumerNotFound) {
		t.Fatalf("the plant did not take: after the administrative refollow the consumer of %s reads %v, want none", r.s.id, err)
	}
	answering.Store(true)
	r.next(t, "an administrative refollow on the second listener that found no consumer", true, func() { awaitPulled(t, r.a.consumers, []string{r.s.id}) })
}

// anotherTaskRepairError has B's session reaper delete the consumer, as reapOnSecond plays it,
// with A held between two pulls, and the server answer the create of B's repair with an error, so
// the consumer stays deleted.
func anotherTaskRepairError(t *testing.T) {
	r := newAnotherTaskRow(t, "repair_error", causeRigConfig{}, causeRigConfig{}, "notifications.team.another")
	r.holdBetweenPulls(t, r.s)
	consumers := r.b.deps.consumers.consumers
	var faulted atomic.Int32
	r.reapOnSecond(t, r.b.causeRig, r.s, func() {
		r.opened(t)
		consumers.SetInfoFault(func(consumer string) error {
			if consumer != r.s.consumer {
				return nil
			}
			faulted.Add(1)
			return &jetstream.APIError{Code: http.StatusInternalServerError, Description: "a consumer call the row planted the server to refuse"}
		})
	}, func() { consumers.SetInfoFault(nil) })
	if faulted.Load() == 0 {
		t.Fatalf("the plant did not take: the second listener's repair made no consumer call for %s", r.s.id)
	}
	r.next(t, "a second listener's repair whose consumer call the server refused", true, nil)
}

// anotherTaskRepairUnanswered is anotherTaskRepairError with B's session-consumer connection going
// through a relay that drops the create of the session's consumer B's repair sends, so its answer
// never comes and the repair ends at the delete's own budget. The rig holds B's delivery bounds on
// a fake that nothing moves (holdRouteBounds), so the row gives B a fake of its own, whose Now
// reads the wall clock as the rig's does, and moves it past the budget once the relay has dropped
// the create. The racing registrations before the repair spend none of the budget, however long a
// loaded runner takes over them.
func anotherTaskRepairUnanswered(t *testing.T) {
	c := newHeartbeatCase(t, causeRigConfig{})
	s := newCauseSession(t, "another_repair_lost", "notifications.team.another")
	relay := testnats.StartUnansweredRelayOn(t, c.url, "$JS.API.CONSUMER.CREATE."+bus.Stream+"."+s.consumer)
	c.keep(t, s)
	b := newRewriteRigWith(t, c.url, false, false, causeRigConfig{deliveryURL: relay.URL()})
	budget := clocktest.New(time.Unix(0, 0))
	b.deps.consumers.clock = clocktest.WithNow(budget, time.Now)
	testwait.Eventually(t, "the second listener's copies to hold the entry and the interest row of "+s.id, func() bool {
		_, err := b.harness.sessions.Get(s.id)
		_, cached := b.harness.registry.Cached(s.id)
		return err == nil && cached
	})
	r := &anotherTaskRow{causeCase: c, b: b, s: s, store: openSessionStore(t, c.url)}
	r.holdBetweenPulls(t, r.s)
	var deleted atomic.Bool
	r.reapOnSecond(t, r.b.causeRig, r.s, func() {
		r.opened(t)
		relay.Arm(1)
		// The repair sends its create once this hook returns, and the hook runs inside the
		// delete on the test's goroutine, so the wait for the drop and the move run on a
		// goroutine of their own. A delete that ends with no create sent stops the wait.
		go func() {
			sent := func() bool { return relay.Sent() > 0 }
			_ = testwait.InHelper("anotherTaskRepairUnanswered", "the second listener's repair to send the create the relay drops", func() bool {
				return sent() || deleted.Load()
			})
			if sent() && !deleted.Load() {
				budget.Advance(sessionConsumerCallTimeout)
			}
		}()
	}, nil)
	deleted.Store(true)
	if relay.Sent() == 0 {
		t.Fatalf("the plant did not take: the second listener's repair sent no create of the consumer of %s", r.s.id)
	}
	r.next(t, "a second listener's repair whose consumer create went unanswered", true, nil)
}

// TestACauseAfterTheLockIsReleasedIsNotErasedByTheFullRegistration holds a full registration of a
// kept session after it has released the session's lock and before it keeps its result
// (listenerDeps.afterRegistrationUnlock), and in that window plants a cause on the answering
// listener: in one row its relay's restart at the ack floor creates the consumer again at a new
// start (recreateAtFloor); in the other a write of the consumer's filter ends on an older interest
// row than the bucket holds. Its first direct read returns the row from before the held
// registration, and its corrective read fails, so the fence leaves that older filter standing.
// Neither bucket's revision moves in this window: the generation check, rather than a revision
// mismatch, must keep the held registration from hiding the cause. The next heartbeat takes the
// full path, repairs the start or filter, and the heartbeat after takes the unchanged path.
func TestACauseAfterTheLockIsReleasedIsNotErasedByTheFullRegistration(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		run  func(t *testing.T)
	}{
		{"ARelayRestartCreatesTheConsumerAgain", lockWindowRestart},
		{"AFilterWriteEndsOnAnOlderInterestRow", lockWindowOlderRow},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t)
		})
	}
}

func lockWindowOlderRow(t *testing.T) {
	const added = "notifications.team.lock-window-newest"
	reads := &olderFilterRead{}
	w := newLockWindowCase(t, "older_row", causeRigConfig{
		storeOptions: []store.OpenOption{store.WithBucketWrap(reads.wrap)},
	})
	interests := openInterestBucket(t, w.url)
	older, err := interests.Get(w.s.id)
	if err != nil {
		t.Fatalf("read the older interest row: %v", err)
	}
	reads.key, reads.older = w.s.id, older
	body := w.s.body.with("topics", []string{"notifications.team.lock-window", added})
	w.held(t, body, "the full registration held past its lock", func() {
		before := interestRevision(t, interests, w.s.id)
		if before <= older.Revision() {
			t.Fatal("the held registration did not store a newer interest row")
		}
		entryStore := openSessionStore(t, w.url)
		entryBefore := entryStore.entry(t, w.s.id)
		exhausted := w.a.logCount(fenceExhaustionLine, w.s.id)
		reads.armed.Store(true)
		err := w.a.deps.consumers.storedFilterWrite(testwait.Context(t), w.a.harness.registry, w.s.id, filterAfterUnsubscribe)
		reads.armed.Store(false)
		if !errors.Is(err, errFilterOlderRow) || reads.reads.Load() != 3 {
			t.Fatalf("the filter write ended %v after %d reads, want the older-row end after the corrective read failed", err, reads.reads.Load())
		}
		requireCauseLogged(t, w.a, w.s, fenceExhaustionLine, exhausted)
		if got := interestRevision(t, interests, w.s.id); got != before {
			t.Errorf("the filter cause moved the interest row from %d to %d; a revision mismatch would hide a missing generation check", before, got)
		}
		if after := entryStore.entry(t, w.s.id); after.revision != entryBefore.revision {
			t.Errorf("the filter cause moved the entry from %d to %d; a revision mismatch would hide a missing generation check", entryBefore.revision, after.revision)
		}
		if slices.Contains(w.a.filters(t, w.s.id), added) {
			t.Fatal("the plant did not leave the older filter standing: the consumer still includes the new topic")
		}
	})
	w.register(t, w.s, "the heartbeat after the held registration answered", wantFullPath)
	topics := requireOnNewestRow(t, w.causeCase, w.s, "after the heartbeat that followed the held registration")
	if !slices.Contains(topics, added) {
		t.Errorf("the newest row lost the topic %s", added)
	}
	w.register(t, w.s, "the heartbeat after that full registration", wantUnchangedPath)
}
