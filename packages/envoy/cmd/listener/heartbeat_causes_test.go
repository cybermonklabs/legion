package main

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
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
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
