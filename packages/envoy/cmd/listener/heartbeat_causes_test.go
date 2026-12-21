package main

// Causes of a full registration that the cause list's rows do not plant whole: a plan from the
// cache that frees a handed-back controller claim, a cause on a listener that does not answer the
// session, a task without its machine's durable binding, a consumer a relay restart created again,
// and a cause that arises once a full registration has released the session's lock.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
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

// newHeartbeatCase observes the requests that identify a registration's path without subscribing
// to absent pull subjects, which would suppress the server's no-responders answer.
func newHeartbeatCase(t *testing.T, cfg causeRigConfig) *causeCase {
	t.Helper()
	return newCauseCaseOn(t, testnats.URL(t), cfg, "$JS.API.CONSUMER.INFO.>")
}

// requireOnNewestRow fails the row unless the consumer of s on rig A filters on what the newest
// interest row the bucket holds for s asks: the filter that row's topics build
// (sessionConsumerFilter), in the forms the consumer is given (bus.SessionConsumerFilters). It
// answers that row's topics.
func requireOnNewestRow(t *testing.T, c *causeCase, s *causeSession, what string) []string {
	t.Helper()
	row, err := c.a.harness.registry.Get(testwait.Context(t), s.id)
	if err != nil {
		t.Fatalf("read the interest row of %s: %v", s.id, err)
	}
	want := bus.SessionConsumerFilters(sessionConsumerFilter(s.id, row.Topics))
	slices.Sort(want)
	if got := c.a.filters(t, s.id); !slices.Equal(got, want) {
		t.Errorf("%s: the consumer of %s filters on %v, want the newest row's %v (topics %v)", what, s.id, got, want, row.Topics)
	}
	return row.Topics
}

// interestRevision is the revision the interest bucket holds the row of sessionID at, read on a
// connection of the row's own.
func interestRevision(t *testing.T, interests natsgo.KeyValue, sessionID string) uint64 {
	t.Helper()
	entry, err := interests.Get(sessionID)
	if err != nil {
		t.Fatalf("read the interest row of %s: %v", sessionID, err)
	}
	return entry.Revision()
}

// TestAFreshPlanThatDiffersFromTheKeptRowTakesTheFullPath follows a session that holds its
// project's controller role, and so follows the role's notice lane, from its claim to the role
// claim reaper's freeing of it. The session's process hands the role back naming no process, so the
// claim, which names that process, is marked handed back and not freed (store.RoleClaim.HandedBack),
// and no registration renews it; the reaper's pass then frees it. The plan the next heartbeat makes
// from the cache no longer gives the session the lane, so that heartbeat takes the full path, warns
// that the lane was not registered, and leaves the lane out of the interest row and the consumer's
// filter; the heartbeat after it takes the unchanged path.
func TestAFreshPlanThatDiffersFromTheKeptRowTakesTheFullPath(t *testing.T) {
	t.Parallel()
	c := newHeartbeatCase(t, causeRigConfig{})
	interests := openInterestBucket(t, c.url)
	s := newCauseSession(t, "fresh_plan", "notifications.team.fresh-plan", causeControllerLane)
	s.body = s.body.with("client_instance_id", holdingProcess)
	c.register(t, s, "the first registration, while no claim names the session", wantFullPath)
	awaitPulled(t, c.a.consumers, []string{s.id})
	c.a.postOK(t, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q,"client_instance_id":%q}`, s.id, causeControllerRole, holdingProcess))
	held := c.register(t, s, "the registration after the session's claim of its project's controller role", wantFullPath)
	if slices.ContainsFunc(held.Warnings, func(warning string) bool {
		return strings.HasPrefix(warning, causeControllerLane+" was not registered")
	}) {
		t.Fatalf("the plant did not take: the registration after the claim warns of the lane %s: %v", causeControllerLane, held.Warnings)
	}
	c.register(t, s, "the heartbeat that finds the session kept with its lane", wantUnchangedPath)
	if topics := requireOnNewestRow(t, c, s, "while the session holds the role"); !slices.Contains(topics, causeControllerLane) {
		t.Fatalf("the plant did not take: the interest row of %s holds %v, without the lane %s its claim gives it", s.id, topics, causeControllerLane)
	}

	before := interestRevision(t, interests, s.id)
	c.a.postOK(t, "/v1/interests/unsubscribe", fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, s.id, contracts.RoleTopicPrefix+causeControllerRole))
	claim := storedRoleClaim(t, c.a.harness.registry, causeControllerRole)
	if claim.HolderSessionID != s.id || !claim.HandedBack {
		t.Fatalf("the plant did not take: the claim after the hand-back is %+v, want it still held by %s and marked handed back", claim, s.id)
	}
	if interestRevision(t, interests, s.id) != before {
		c.fullThenUnchanged(t, s, "the hand-back, which moved the interest row")
	} else {
		c.register(t, s, "the heartbeat after the hand-back, which freed no claim", wantUnchangedPath)
	}

	// A live window of zero: the pass frees the marked claim now, rather than a live window after
	// its last renewal, which no registration makes once the claim is marked.
	sweep, err := c.a.harness.registry.ReapRoleClaims(testwait.Context(t), func(string) bool { return true }, c.a.harness.sessions.TTL(), 0)
	if err != nil || sweep.Reaped != 1 {
		t.Fatalf("the plant did not take: the role claim reaper's pass freed %+v, %v; want the handed-back claim", sweep, err)
	}
	if freed := storedRoleClaim(t, c.a.harness.registry, causeControllerRole); freed.HolderSessionID != "" {
		t.Fatalf("the plant did not take: the claim after the reaper's pass is %+v, want none", freed)
	}

	requireCauseLaneDropped(t, c.register(t, s, "the heartbeat after the reaper freed the handed-back claim", wantFullPath), s)
	topics := requireOnNewestRow(t, c, s, "after the full registration that followed the freed claim")
	if slices.Contains(topics, causeControllerLane) {
		t.Errorf("after the freed claim the interest row of %s holds %v, want the lane %s gone from it", s.id, topics, causeControllerLane)
	}
	for _, filter := range bus.SessionConsumerFilters([]string{causeControllerLane}) {
		if slices.Contains(c.a.filters(t, s.id), filter) {
			t.Errorf("after the freed claim the consumer of %s still filters on %s, the lane %s", s.id, filter, causeControllerLane)
		}
	}
	c.register(t, s, "the heartbeat after that full registration", wantUnchangedPath)
}

// anotherTaskRow is one row of TestACauseOnAnotherTaskReachesTheHeartbeatThroughARevision: rig A
// answers the session's heartbeats and holds its machine's durable binding, and rig B, a second
// listener of the same server, meets the cause and makes the rewrites a cause asks of it as main
// wires them (rewriteRig).
type anotherTaskRow struct {
	*causeCase
	b      *rewriteRig
	s      *causeSession
	store  sessionStore
	window *rewriteWindow
	before storedEntry
}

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

// opened opens the row's window on rig B's rewrites from here on, and reads the entry as it stands
// now, none where a stop deleted it.
func (r *anotherTaskRow) opened(t *testing.T) {
	t.Helper()
	r.window = r.b.window(t, r.s.id)
	r.before = storedEntry{}
	if entry, err := r.store.kv.Get(r.s.id); err == nil {
		r.before = storedEntry{revision: entry.Revision(), value: slices.Clone(entry.Value())}
	} else if !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("read the entry of %s: %v", r.s.id, err)
	}
}

// next requires what each row requires once rig B has met its cause and its rewrites have ended:
// where rewritten, B wrote the entry back unchanged, its bytes kept and its revision moved; B's
// envoy_session_consumer_repair_rewrites_total rose by each compare-and-swap it sent; A's next
// heartbeat takes the full path and leaves the consumer on the newest row; and, once settle has
// let A's relay settle where it is set, the heartbeat after takes the unchanged path.
func (r *anotherTaskRow) next(t *testing.T, cause string, rewritten bool, settle func()) {
	t.Helper()
	r.b.rewrites.await(testwait.Context(t))
	r.wire.syncConsumer(t, r.b.deps.consumers.consumers)
	if rewritten {
		r.store.requireRewritten(t, r.s.id, r.before, "the second listener's rewrite after "+cause)
		r.window.requireCounted(t, "the second listener's rewrites after "+cause, 1)
	} else {
		r.window.requireCounted(t, "the second listener's rewrites after "+cause, 0)
	}
	r.register(t, r.s, "A's heartbeat after "+cause, wantFullPath)
	requireOnNewestRow(t, r.causeCase, r.s, "after A's full registration that followed "+cause)
	if settle != nil {
		settle()
	}
	r.register(t, r.s, "A's heartbeat after the full registration that followed "+cause, wantUnchangedPath)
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

// nextAfterFailedRepair waits for A's relay after the full registration recreates the consumer.
// The relay reads the consumer before its first pull. Wait for that pull so the next heartbeat's
// wire window excludes the relay's read.
func (r *anotherTaskRow) nextAfterFailedRepair(t *testing.T, cause string) {
	t.Helper()
	r.next(t, cause, true, func() { awaitPulled(t, r.a.consumers, []string{r.s.id}) })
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
	r.nextAfterFailedRepair(t, "a second listener's repair whose consumer call the server refused")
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
	r.nextAfterFailedRepair(t, "a second listener's repair whose consumer create went unanswered")
}

// TestATaskWithoutTheDurableBindingRunsTheFullPath takes its machine's durable binding from the
// listener that answers a kept session, and gives it back. The memory of full registrations holds
// nothing once the binding is lost; each heartbeat while the listener holds no binding takes the
// full path; the memory holds nothing either once the binding is back, before any heartbeat; and
// the first heartbeat after it takes the full path, and the one after that the unchanged path.
func TestATaskWithoutTheDurableBindingRunsTheFullPath(t *testing.T) {
	t.Parallel()
	c := newHeartbeatCase(t, causeRigConfig{})
	s := newCauseSession(t, "binding", "notifications.team.binding")
	c.keep(t, s)
	requireRegistrationMemory(t, c.a, 1, "the kept session, before the listener loses its binding")

	c.a.relays.setOwned(false)
	awaitRegistrationMemory(t, c.a, 0, "the listener lost its machine's durable binding")
	c.register(t, s, "a heartbeat while the listener holds no durable binding", wantFullPath)
	c.register(t, s, "a second heartbeat while the listener holds no durable binding", wantFullPath)

	c.a.relays.setOwned(true)
	awaitPulled(t, c.a.consumers, []string{s.id})
	requireRegistrationMemory(t, c.a, 0, "the listener regained its machine's durable binding, before any heartbeat")
	c.fullThenUnchanged(t, s, "the listener regained its machine's durable binding")
}

// TestAConsumerARestartRecreatedIsAnsweredAtItsNewStart has a kept session's relay create its
// consumer again at a new start through its restart at the ack floor (recreateAtFloor). The next
// heartbeat takes the full path, and its answer and the entry it writes name the consumer's actual
// new start; the heartbeat after takes the unchanged path and answers that start too.
func TestAConsumerARestartRecreatedIsAnsweredAtItsNewStart(t *testing.T) {
	t.Parallel()
	relayClock := clocktest.New(time.Now())
	c := newHeartbeatCase(t, causeRigConfig{relayClock: relayClock})
	s := newCauseSession(t, "restart_start", "notifications.team.restart-start")
	c.keep(t, s)
	old := c.a.startSeq(t, s.id)
	c.recreateAtFloor(t, s, relayClock)
	start := c.a.startSeq(t, s.id)
	if start <= old {
		t.Fatalf("the plant did not take: the restart left the consumer of %s at %d, want a start past %d", s.id, start, old)
	}
	awaitPulled(t, c.a.consumers, []string{s.id})
	answer := c.register(t, s, "the heartbeat after the relay's restart created the consumer again", wantFullPath)
	requireConsumerStart(t, answer, start, "the full registration after the restart")
	if entry, err := c.a.harness.sessions.Get(s.id); err != nil || entry.ConsumerStart != start {
		t.Errorf("the full registration after the restart stored consumer_start %d (%v), want the consumer's new start %d", entry.ConsumerStart, err, start)
	}
	requireConsumerStart(t, c.register(t, s, "the heartbeat after that full registration", wantUnchangedPath), start, "the unchanged heartbeat after it")
}

// requireConsumerStart fails the row unless answer's delivery names start.
func requireConsumerStart(t *testing.T, answer subscribeAnswer, start uint64, what string) {
	t.Helper()
	if answer.Delivery == nil || answer.Delivery.ConsumerStart != start {
		t.Errorf("%s answered %s, want consumer_start %d", what, answer.raw, start)
	}
}

// lockWindowCase is a row of TestACauseAfterTheLockIsReleasedIsNotErasedByTheFullRegistration: a
// kept session on rig A, whose hook after a registration releases the session's lock
// (listenerDeps.afterRegistrationUnlock) the row sets and clears.
type lockWindowCase struct {
	*causeCase
	s        *causeSession
	unlocked causeHook
}

func newLockWindowCase(t *testing.T, name string, cfg causeRigConfig) *lockWindowCase {
	t.Helper()
	w := &lockWindowCase{causeCase: newHeartbeatCase(t, cfg)}
	// Set before any request reads it; the row arms it through the hook.
	w.a.deps.afterRegistrationUnlock = w.unlocked.call
	w.s = newCauseSession(t, "lock_window_"+name, "notifications.team.lock-window")
	w.keep(t, w.s)
	return w
}

// held sends a full registration of the session with body on a goroutine of its own, holds it once
// it has released the session's lock and before it keeps its result, runs act on the test goroutine
// while it is held, then lets it go and requires it answered 200 by the full path. It answers that
// registration's answer.
func (w *lockWindowCase) held(t *testing.T, body causeBody, what string, act func()) subscribeAnswer {
	t.Helper()
	pause := newCausePause(t, w.s.id)
	w.unlocked.set(pause.hold)
	defer w.unlocked.set(nil)
	fullBefore, _ := w.a.registrations(t)
	call := sendAsync(w.a, http.MethodPost, "/v1/interests/subscribe", w.s.encoded(t, body))
	if !pause.reachedBefore(t, what+" to release the session's lock", call.done) {
		t.Fatalf("%s answered %d %s without reaching the hook after its lock's release", what, call.recorder.Code, call.recorder.Body.String())
	}
	act()
	pause.release()
	testwait.Receive(t, what+" to be answered", call.done)
	if call.recorder.Code != http.StatusOK {
		t.Fatalf("%s was answered %d %s, want 200", what, call.recorder.Code, call.recorder.Body.String())
	}
	if fullAfter, _ := w.a.registrations(t); fullAfter-fullBefore != 1 {
		t.Errorf("%s moved envoy_listener_registrations_total full by %d, want 1", what, fullAfter-fullBefore)
	}
	answer := subscribeAnswer{raw: call.recorder.Body.String()}
	if err := json.Unmarshal([]byte(answer.raw), &answer); err != nil {
		t.Fatalf("decode the answer to %s: %v: %s", what, err, answer.raw)
	}
	w.s.body = body
	return answer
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

func lockWindowRestart(t *testing.T) {
	relayClock := clocktest.New(time.Now())
	w := newLockWindowCase(t, "restart", causeRigConfig{relayClock: relayClock})
	old := w.a.startSeq(t, w.s.id)
	var start uint64
	body := w.s.body.with("title", "a session whose registration is held past its lock")
	held := w.held(t, body, "the full registration held past its lock", func() {
		w.recreateAtFloor(t, w.s, relayClock)
		start = w.a.startSeq(t, w.s.id)
	})
	if start <= old {
		t.Fatalf("the plant did not take: the restart in the window left the consumer of %s at %d, want a start past %d", w.s.id, start, old)
	}
	t.Logf("the held registration answered %s, with the consumer at %d once it answered", held.raw, start)
	awaitPulled(t, w.a.consumers, []string{w.s.id})
	answer := w.register(t, w.s, "the heartbeat after the held registration answered", wantFullPath)
	requireConsumerStart(t, answer, start, "the heartbeat after the held registration")
	if entry, err := w.a.harness.sessions.Get(w.s.id); err != nil || entry.ConsumerStart != start {
		t.Errorf("the heartbeat after the held registration stored consumer_start %d (%v), want the consumer's new start %d", entry.ConsumerStart, err, start)
	}
	requireOnNewestRow(t, w.causeCase, w.s, "after the heartbeat that followed the held registration")
	requireConsumerStart(t, w.register(t, w.s, "the heartbeat after that full registration", wantUnchangedPath), start, "the unchanged heartbeat after it")
}

// olderFilterRead makes one filter write read the row from before the held registration, as a
// lagging replica can. The fence's read sees the real newest row, but the corrective pass's read
// fails, leaving the first pass's older filter on the consumer. No stored revision changes.
type olderFilterRead struct {
	natsgo.KeyValue
	key   string
	older natsgo.KeyValueEntry
	armed atomic.Bool
	reads atomic.Int32
}

// wrap installs k over kv's legacy handle, which the interest registry's reads go through; k holds
// no write, so kv's jetstream handle stays as it is.
func (k *olderFilterRead) wrap(kv bus.KeyValue) bus.KeyValue {
	k.KeyValue = kv.Legacy()
	return bus.NewKeyValue(k, kv.WatchHandle(), kv.Streams())
}

func (k *olderFilterRead) Get(key string) (natsgo.KeyValueEntry, error) {
	if k.armed.Load() && key == k.key {
		switch k.reads.Add(1) {
		case 1:
			return k.older, nil
		case 3:
			return nil, errCausePlantedRead
		}
	}
	return k.KeyValue.Get(key)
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
