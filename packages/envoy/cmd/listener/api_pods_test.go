package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// A session registered through one pod a moment ago is in the session bucket before the other pod's
// cache has it. A send or a role claim through that other pod reads the bucket on a cache miss, so it
// is answered rather than refused as `no live session` or `session is not registered`.
func TestSendAndRoleSetThroughAPodWhoseCacheHasNotSeenTheRegistrationAnswer200(t *testing.T) {
	t.Parallel()
	t.Run("send", func(t *testing.T) {
		claimant, observer := trailingListeners(t)
		if err := claimant.sessions.Put("ses_unseen", session.SessionEntry{Port: 4242, MachineID: "test-machine"}); err != nil {
			t.Fatalf("register ses_unseen through the other pod: %v", err)
		}
		recorder := httptest.NewRecorder()
		sendHandler(observer, logging.New("test")).ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/messages/send",
			strings.NewReader(`{"target_session":"ses_unseen","message":"hello"}`)))
		if recorder.Code != http.StatusOK {
			t.Fatalf("send to a session this pod's cache has not seen: status %d %s, want 200", recorder.Code, recorder.Body.String())
		}
	})
	t.Run("role set", func(t *testing.T) {
		claimant, observer := trailingListeners(t)
		if err := claimant.sessions.Put("ses_unseen", session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
			t.Fatalf("register ses_unseen through the other pod: %v", err)
		}
		recorder := httptest.NewRecorder()
		roleSetHandler(observer, "test-machine", logging.New("test")).ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/roles/set",
			strings.NewReader(`{"session_id":"ses_unseen","role":"unseen"}`)))
		if recorder.Code != http.StatusOK {
			t.Fatalf("role set for a session this pod's cache has not seen: status %d %s, want 200", recorder.Code, recorder.Body.String())
		}
		if holder, err := claimant.registry.RoleHolder("unseen"); err != nil || holder != "ses_unseen" {
			t.Fatalf("unseen's holder after the role set = %q, %v; want ses_unseen", holder, err)
		}
		// The session registered no interest row, so the claim writes none and answers its row's
		// topics as an empty list, which envoy-client's RoleSetWireSchema parses where it refuses
		// null.
		t.Logf("the role set of a session with no interest row answered %s", strings.TrimSpace(recorder.Body.String()))
		if !strings.Contains(recorder.Body.String(), `"topics":[]`) {
			t.Errorf("the role set answered %s, want topics as an empty list", recorder.Body.String())
		}
		if row, _, err := claimant.registry.RefreshAt(testwait.Context(t), "ses_unseen"); !errors.Is(err, nats.ErrKeyNotFound) {
			t.Errorf("ses_unseen's interest row after the role set = %+v, %v; want none", row, err)
		}
	})
}

// A claimant whose last registration is past the gone horizon, while the session bucket still
// holds its record, is granted its role: the claim route takes the claimant's record in any state
// until the bucket's maximum age would drop it (session.SessionRegistry.Get, and RefreshFromLeader
// on a cache miss). A Legion pane's claim boot stops its pane on a 404 (claimRoleAtFirstTurn,
// packages/pi-shared/src/legion-claim-core.ts, which claude-envoy's Legion pane runs through
// bootLegionClaim), and a deployed pane cannot change. The record is stored with updated_at two
// hours back in a new KV entry, so it reads gone (session.StateOf) and stands inside the bucket's
// maximum age. It is claimed through a pod whose cache holds it and through one whose cache has
// not seen it. A claimant the bucket holds no record of is still answered 404 "session is not
// registered".
func TestARoleSetForAClaimantLastSeenPastTheGoneHorizonIsGrantedAsAtTheBase(t *testing.T) {
	t.Parallel()
	claim := func(d *listenerDeps, sessionID, role string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		roleSetHandler(d, "test-machine", logging.New("test")).ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/roles/set",
			strings.NewReader(fmt.Sprintf(`{"session_id":%q,"role":%q}`, sessionID, role))))
		return recorder
	}
	// lastSeenPastTheHorizon stores sessionID's registration through claimant's bucket as a writer
	// stores it, last registered two gone horizons ago, and waits for claimant's cache, which
	// follows the bucket, to read it gone.
	lastSeenPastTheHorizon := func(t *testing.T, claimant *listenerDeps, sessionID string) {
		t.Helper()
		kv, err := claimant.client.JS().KeyValue(bus.SessionBucket)
		if err != nil {
			t.Fatalf("open %s: %v", bus.SessionBucket, err)
		}
		lastSeen := time.Now().Add(-2 * session.GoneHorizon).UnixMilli()
		record := fmt.Sprintf(`{"session_id":%q,"port":0,"machine_id":"test-machine","self_subscribed":true,"updated_at":%d,"projects":null}`, sessionID, lastSeen)
		if _, err := kv.Put(sessionID, []byte(record)); err != nil {
			t.Fatalf("store %s's registration: %v", sessionID, err)
		}
		waitFor(t, "the claimant pod's cache to read "+sessionID+" gone", func() bool {
			entry, state := claimant.sessions.Lookup(sessionID)
			return entry.SessionID == sessionID && state == session.Gone
		})
		if _, err := claimant.sessions.Get(sessionID); err != nil {
			t.Fatalf("UNKNOWN: %s's record is past the cache's expiry (%v), so the row tests nothing", sessionID, err)
		}
	}

	t.Run("granted through a pod whose cache holds the record", func(t *testing.T) {
		claimant, _ := trailingListeners(t)
		const sessionID, role = "ses_past_horizon_cached", "past-horizon-cached"
		lastSeenPastTheHorizon(t, claimant, sessionID)
		if recorder := claim(claimant, sessionID, role); recorder.Code != http.StatusOK {
			t.Fatalf("role set for a claimant last seen past the gone horizon: status %d %s, want 200", recorder.Code, recorder.Body.String())
		}
		if holder, err := claimant.registry.RoleHolder(role); err != nil || holder != sessionID {
			t.Fatalf("%s's holder after the role set = %q, %v; want %s", role, holder, err, sessionID)
		}
	})

	t.Run("granted through a pod whose cache has not seen the record", func(t *testing.T) {
		claimant, observer := trailingListeners(t)
		const sessionID, role = "ses_past_horizon_unseen", "past-horizon-unseen"
		lastSeenPastTheHorizon(t, claimant, sessionID)
		if _, err := observer.sessions.Get(sessionID); err == nil {
			t.Fatalf("UNKNOWN: the observer pod's cache already holds %s, so the claim never reads the bucket", sessionID)
		}
		if recorder := claim(observer, sessionID, role); recorder.Code != http.StatusOK {
			t.Fatalf("role set through a pod whose cache has not seen a claimant last seen past the gone horizon: status %d %s, want 200", recorder.Code, recorder.Body.String())
		}
		if holder, err := claimant.registry.RoleHolder(role); err != nil || holder != sessionID {
			t.Fatalf("%s's holder after the role set = %q, %v; want %s", role, holder, err, sessionID)
		}
	})

	t.Run("404 for a claimant the bucket holds no record of", func(t *testing.T) {
		claimant, _ := trailingListeners(t)
		const sessionID, role = "ses_never_registered", "never-registered"
		recorder := claim(claimant, sessionID, role)
		if recorder.Code != http.StatusNotFound || !strings.Contains(recorder.Body.String(), "session is not registered") {
			t.Fatalf("role set for a claimant the bucket holds no record of: status %d %s, want 404 session is not registered", recorder.Code, recorder.Body.String())
		}
		if holder, err := claimant.registry.RoleHolder(role); err != nil || holder != "" {
			t.Fatalf("%s's holder after the refused role set = %q, %v; want none", role, holder, err)
		}
	})
}

// A role set rewrites the claimant's registration as self-subscribed through this listener. On a pod
// whose cache holds an older copy, that rewrite lands on what the bucket holds, so the newer host
// another pod recorded is kept rather than replaced by the stale copy's.
func TestARoleSetOnAPodWhoseCacheTrailsKeepsTheNewerHost(t *testing.T) {
	t.Parallel()
	claimant, observer := trailingListeners(t)
	const sessionID = "ses_moved"
	register := func(host string) {
		t.Helper()
		if err := claimant.sessions.Put(sessionID, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true, Host: host}); err != nil {
			t.Fatalf("register %s on %s through the other pod: %v", sessionID, host, err)
		}
	}
	register("example-host-a")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := observer.sessions.Refresh(ctx, sessionID); err != nil {
		t.Fatalf("load %s into the trailing pod's cache: %v", sessionID, err)
	}
	register("example-host-b")
	recorder := httptest.NewRecorder()
	roleSetHandler(observer, "test-machine", logging.New("test")).ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/roles/set",
		strings.NewReader(`{"session_id":"ses_moved","role":"mover"}`)))
	if recorder.Code != http.StatusOK {
		t.Fatalf("role set on the trailing pod: status %d %s, want 200", recorder.Code, recorder.Body.String())
	}
	got, err := claimant.sessions.Refresh(ctx, sessionID)
	if err != nil {
		t.Fatalf("read %s back: %v", sessionID, err)
	}
	if got.Host != "example-host-b" || !got.SelfSubscribed {
		t.Fatalf("stored registration after the role set = %+v, want host example-host-b, self-subscribed", got)
	}
}

// A soft claim is weighed on the client instance its registration carries - one Oh My Pi Envoy
// extension instance, one Claude Code channel-server process - and that id names the client, never
// the listener pod that took the registration. Every pod of the machine serves `/v1`, so a session
// that registers and claims through the other pod after a take-over must be answered exactly as the
// pod that registered its predecessor would have answered: the same conversation's fork takes the
// role, another client instance is refused. The claiming pod's cache has not seen the predecessor's
// registration, so it is read from the bucket the pods share.
func TestASoftClaimThroughAnotherPodWeighsTheClientInstanceNotThePod(t *testing.T) {
	t.Parallel()
	const (
		forkingInstance = "4f1c2a9e8b7d6c5a4f1c2a9e8b7d6c5a"
		otherInstance   = "9b8a7c6d5e4f3a2b9b8a7c6d5e4f3a2b"
	)
	// ses_pred registers and claims role through one pod; ses_child, belonging to
	// claimantInstance, then registers and soft-claims role through the other.
	claimThroughTheOtherPod := func(t *testing.T, role, claimantInstance string) (predecessorPod, claimPod *listenerDeps, recorder *httptest.ResponseRecorder) {
		t.Helper()
		predecessorPod, claimPod = trailingListeners(t)
		register := func(d *listenerDeps, sessionID, instanceID string) {
			t.Helper()
			entry := session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true, ClientInstanceID: instanceID}
			if err := d.sessions.Put(sessionID, entry); err != nil {
				t.Fatalf("register %s through its own pod: %v", sessionID, err)
			}
		}
		claim := func(d *listenerDeps, body string) *httptest.ResponseRecorder {
			t.Helper()
			recorder := httptest.NewRecorder()
			roleSetHandler(d, "test-machine", logging.New("test")).ServeHTTP(recorder,
				httptest.NewRequest(http.MethodPost, "/v1/roles/set", strings.NewReader(body)))
			return recorder
		}
		register(predecessorPod, "ses_pred", forkingInstance)
		if seed := claim(predecessorPod, `{"session_id":"ses_pred","role":"`+role+`"}`); seed.Code != http.StatusOK {
			t.Fatalf("ses_pred claims %s through its own pod: status %d %s", role, seed.Code, seed.Body.String())
		}
		register(claimPod, "ses_child", claimantInstance)
		if _, err := claimPod.sessions.Get("ses_pred"); err == nil {
			t.Fatal("the claiming pod's cache already holds the predecessor, so the claim never has to read the bucket")
		}
		return predecessorPod, claimPod, claim(claimPod,
			`{"session_id":"ses_child","role":"`+role+`","soft":true,"previous_session_id":"ses_pred"}`)
	}

	t.Run("the predecessor's own client instance takes the role through the other pod", func(t *testing.T) {
		predecessorPod, _, recorder := claimThroughTheOtherPod(t, "forked", forkingInstance)
		if recorder.Code != http.StatusOK {
			t.Fatalf("soft claim of the same client instance's role through the other pod: status %d %s, want 200", recorder.Code, recorder.Body.String())
		}
		if holder, err := predecessorPod.registry.RoleHolder("forked"); err != nil || holder != "ses_child" {
			t.Fatalf("forked's holder after the claim = %q, %v; want ses_child", holder, err)
		}
	})

	t.Run("another client instance is refused through the other pod", func(t *testing.T) {
		predecessorPod, _, recorder := claimThroughTheOtherPod(t, "contested", otherInstance)
		if recorder.Code != http.StatusConflict || !strings.Contains(recorder.Body.String(), `"holder":"ses_pred"`) {
			t.Fatalf("soft claim naming a live predecessor of another client instance through the other pod: status %d %s, want 409 naming ses_pred", recorder.Code, recorder.Body.String())
		}
		if holder, err := predecessorPod.registry.RoleHolder("contested"); err != nil || holder != "ses_pred" {
			t.Fatalf("contested's holder after the refused claim = %q, %v; want ses_pred", holder, err)
		}
	})
}

// racedSessionKV is a session bucket another writer races on every Create and Update, so each
// write's expected revision is stale.
type racedSessionKV struct {
	nats.KeyValue
}

// racedSessionValue is the registration racedSessionKV's other writer stores before each write.
const racedSessionValue = `{"port":0,"machine_id":"box-b","self_subscribed":true}`

func (kv racedSessionKV) race(key string) {
	_, _ = kv.KeyValue.Put(key, []byte(racedSessionValue))
}

func (kv racedSessionKV) Create(key string, value []byte) (uint64, error) {
	kv.race(key)
	return kv.KeyValue.Create(key, value)
}

func (kv racedSessionKV) Update(key string, value []byte, last uint64) (uint64, error) {
	kv.race(key)
	return kv.KeyValue.Update(key, value, last)
}

// raceSessionWrites makes every registration write of sessions lose its compare-and-set, by swapping
// the handle its watcher hands out, as stallSessionReads does; delivery is as swapSessionHandle
// takes it.
func raceSessionWrites(t *testing.T, delivery *sessionDelivery, sessions *session.SessionRegistry) {
	t.Helper()
	swapSessionBucket(t, delivery, sessions, func(kv nats.KeyValue) nats.KeyValue {
		return racedSessionKV{KeyValue: kv}
	})
}

// racedInterestKV is an interest bucket another writer races on every Create and Update after the
// first spared, as racedSessionKV races the session bucket: before each raced write it stores a row
// of the key's session naming another machine and racedInterestTopic, so the write's expected
// revision is stale. A reader takes that row for the session's own (store's boundInterest), so a
// writer that reads it again writes over it, and loses again.
type racedInterestKV struct {
	nats.KeyValue
	// spared counts down the writes that pass unraced.
	spared *atomic.Int64
}

// racedInterestTopic is the topic racedInterestKV's other writer stores.
const racedInterestTopic = "notifications.team.racer"

func (kv racedInterestKV) race(key string) {
	if kv.spared.Add(-1) >= 0 {
		return
	}
	row := fmt.Sprintf(`{"session_id":%q,"machine_id":"box-b","topics":[%q],"updated_at":%d}`, key, racedInterestTopic, time.Now().UnixMilli())
	_, _ = kv.KeyValue.Put(key, []byte(row))
}

func (kv racedInterestKV) Create(key string, value []byte) (uint64, error) {
	kv.race(key)
	return kv.KeyValue.Create(key, value)
}

func (kv racedInterestKV) Update(key string, value []byte, last uint64) (uint64, error) {
	kv.race(key)
	return kv.KeyValue.Update(key, value, last)
}

// raceInterestWrites makes every interest write of registry after the first spared lose its
// compare-and-set (racedInterestKV), by swapping the handle its watcher hands out, as
// breakInterestReads does: the replacement watches the real bucket and feeds nothing, so the
// registry's own copy stays as the stopped watcher left it.
func raceInterestWrites(t *testing.T, registry *store.Registry, spared int64) {
	t.Helper()
	field := reflect.ValueOf(registry).Elem().FieldByName("watcher")
	watcher := reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem()
	stopped := watcher.Interface().(*kvwatch.Watcher)
	current := stopped.KV()
	stopped.Stop()
	left := new(atomic.Int64)
	left.Store(spared)
	racing := racedInterestKV{KeyValue: current.Legacy(), spared: left}
	raced := bus.NewKeyValue(racing, watchHandleFor(racing, current.WatchHandle()), current.Streams())
	replacement := kvwatch.New("interest registry", raced, feedsNothing{})
	watcher.Set(reflect.ValueOf(replacement))
	t.Cleanup(replacement.Stop)
	replacement.Start()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := replacement.WaitComplete(ctx); err != nil {
		t.Fatalf("the watcher reading through the raced handle never completed a read of the bucket: %v", err)
	}
}

// racedRoleKV is a role bucket in which another session claims a role before each Update, the
// write every claim sends (store.Registry.SetRoleWithPrevious), so the claim's expected revision is
// stale.
type racedRoleKV struct {
	nats.KeyValue
}

func (kv racedRoleKV) Update(key string, value []byte, last uint64) (uint64, error) {
	kv.race(key)
	return kv.KeyValue.Update(key, value, last)
}

// race stores another session's claim of key, ahead of a claim's update through this handle or
// its jetstream twin.
func (kv racedRoleKV) race(key string) {
	claim := fmt.Sprintf(`{"holder_session_id":"ses_racer","claimed_at":%d}`, time.Now().UnixMilli())
	_, _ = kv.KeyValue.Put(key, []byte(claim))
}

// A registration write that loses its compare-and-set on every attempt is a transient failure: the
// role set answers 503 with Retry-After: 1, never a 500 or an overwrite of the other writer's
// value. The answer opens with busUnansweredPrefix and names the write conflict
// (session.ErrWriteConflict, which storeAnswer counts as the store's own answer and writeNATSError
// answers as its 503). A Legion pane's claim reads any 503 of a role set as the listener asking it
// to claim again, by its status alone (listenerAskedToClaimAgain,
// packages/pi-shared/src/legion-claim-core.ts). The session bucket still holds the other writer's
// value, and the role is claimed by nobody: the claim is written only after the registration. The
// route runs on a clock that stands still (onStillClock), so its budget never ends the writes
// before they have lost every race, however slow the machine: on the wall clock a loaded runner
// spent the budget first, and the answer named the deadline, not the conflict.
func TestARoleSetWhoseRegistrationWriteLosesEveryRaceAnswers503(t *testing.T) {
	t.Parallel()
	_, observer := trailingListeners(t)
	onStillClock(observer, clocktest.New(time.Now()))
	if err := observer.sessions.Put("ses_raced", session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
		t.Fatalf("register ses_raced: %v", err)
	}
	raceSessionWrites(t, observer.consumers, observer.sessions)
	recorder := httptest.NewRecorder()
	roleSetHandler(observer, "test-machine", logging.New("test")).ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/roles/set",
		strings.NewReader(`{"session_id":"ses_raced","role":"raced"}`)))
	if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Retry-After") != "1" {
		t.Fatalf("role set while every registration write races: status %d, Retry-After %q, %s; want 503 with Retry-After 1",
			recorder.Code, recorder.Header().Get("Retry-After"), recorder.Body.String())
	}
	var refusal listenerwire.APIError
	if err := json.Unmarshal(recorder.Body.Bytes(), &refusal); err != nil {
		t.Fatalf("decode the refusal %s: %v", recorder.Body.String(), err)
	}
	if !strings.HasPrefix(refusal.Error, busUnansweredPrefix+": ") || !strings.Contains(refusal.Error, session.ErrWriteConflict.Error()) {
		t.Fatalf("the refusal reads %q, want it to open with %q and name the write conflict (%q)",
			refusal.Error, busUnansweredPrefix+": ", session.ErrWriteConflict)
	}
	sessionKV, err := observer.client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open %s: %v", bus.SessionBucket, err)
	}
	entry, err := sessionKV.Get("ses_raced")
	if err != nil {
		t.Fatalf("read ses_raced from %s: %v", bus.SessionBucket, err)
	}
	if got := string(entry.Value()); got != racedSessionValue {
		t.Fatalf("ses_raced's registration after the role set = %s, want the other writer's %s", got, racedSessionValue)
	}
	if holder, err := observer.registry.RoleHolder("raced"); err != nil || holder != "" {
		t.Fatalf("raced's holder after the refused role set = %q, %v; want none", holder, err)
	}
}

// Deployed envoy-client reads a 503 as the message bus not answering only when its error opens
// with busUnansweredPrefix (isBusUnanswered, packages/envoy-client/src/transport.ts), and reads any
// other 503 of a registration, but the edge's repositories_unknown (github_withheld), as a refusal
// that left the session no consumer (refusalKind, packages/envoy-client/src/inbound-outage.ts). A
// write that lost its compare-and-set to another writer on every attempt and ends as
// session.ErrWriteConflict, store.ErrInterestTopicsNotMerged or store.ErrInterestTopicsNotRemoved
// stored nothing and took no consumer away, so writeNATSError, handed one, answers it as a 503 with
// Retry-After: 1 whose error opens with that prefix and names the lost write. The subtests drive a
// subscribe's entry write, an unsubscribe's removal, and a role set's claimant refresh, its claim's
// interest merge and the removal that rolls that merge back, each into one of these errors, and
// hand writeBusUnavailable one: writeBusUnavailable gives writeNATSError such an error with a
// message of its own under the prefix, and that message is kept whole, the prefix said once. Each
// subtest's pod runs on a clock that stands still (onStillClock), so a route's budget never ends
// its writes before they have lost: on the wall clock a loaded runner spent the subscribe's 5 s
// budget first, and the answer named the deadline, not the lost write.
func TestALostWriteAnswersA503ThatDeployedClientsReadAsABusOutage(t *testing.T) {
	t.Parallel()
	// busOutage fails the test unless recorder holds a 503 with Retry-After: 1 whose error opens
	// with busUnansweredPrefix and names lost, and returns that error.
	busOutage := func(t *testing.T, recorder *httptest.ResponseRecorder, lost error) string {
		t.Helper()
		var answer listenerwire.APIError
		if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
			t.Fatalf("decode the answer %s: %v", recorder.Body.String(), err)
		}
		if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Retry-After") != "1" ||
			!strings.HasPrefix(answer.Error, busUnansweredPrefix+": ") || !strings.Contains(answer.Error, lost.Error()) {
			t.Fatalf("status %d, Retry-After %q, error %q; want 503, Retry-After 1 and an error that opens with %q and names %q",
				recorder.Code, recorder.Header().Get("Retry-After"), answer.Error, busUnansweredPrefix+": ", lost)
		}
		return answer.Error
	}
	post := func(handler http.Handler, path, body string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
		return recorder
	}
	// registered is the observing pod of trailingListeners with ses_raced registered through it,
	// as a role set's claimant must be.
	registered := func(t *testing.T) *listenerDeps {
		t.Helper()
		_, d := trailingListeners(t)
		onStillClock(d, clocktest.New(time.Now()))
		if err := d.sessions.Put("ses_raced", session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
			t.Fatalf("register ses_raced: %v", err)
		}
		return d
	}
	// subscribed stores ses_raced's interest row through d, naming topics.
	subscribed := func(t *testing.T, d *listenerDeps, topics ...string) {
		t.Helper()
		if _, err := storetest.Upsert(d.registry, store.Interest{SessionID: "ses_raced", MachineID: "test-machine"}, topics); err != nil {
			t.Fatalf("store ses_raced's interest row: %v", err)
		}
	}
	logger := logging.New("test")
	const claim = `{"session_id":"ses_raced","role":"raced"}`

	t.Run("subscribe/ErrWriteConflict", func(t *testing.T) {
		_, d := trailingListeners(t)
		// A registration asks for the session's own consumer, so the pod serves session consumers.
		d.consumers = setupSessionConsumers(t, d.client)
		raceSessionWrites(t, d.consumers, d.sessions)
		onStillClock(d, clocktest.New(time.Now()))
		busOutage(t, post(subscribeHandler(d, "test-machine", logger), "/v1/interests/subscribe",
			`{"session_id":"ses_raced","topics":["notifications.team.example"],"dir":"/work","delivery":{"consumer":true,"epoch":"e"}}`),
			session.ErrWriteConflict)
	})
	t.Run("unsubscribe/ErrInterestTopicsNotRemoved", func(t *testing.T) {
		_, d := trailingListeners(t)
		onStillClock(d, clocktest.New(time.Now()))
		subscribed(t, d, "notifications.team.kept", "notifications.team.leaving")
		raceInterestWrites(t, d.registry, 0)
		routes := http.NewServeMux()
		registerV1Routes(routes, d, "test-machine", logger)
		busOutage(t, post(routes, "/v1/interests/unsubscribe", `{"session_id":"ses_raced","topics":["notifications.team.leaving"]}`),
			store.ErrInterestTopicsNotRemoved)
	})
	t.Run("roles-set/ErrWriteConflict", func(t *testing.T) {
		d := registered(t)
		raceSessionWrites(t, d.consumers, d.sessions)
		busOutage(t, post(roleSetHandler(d, "test-machine", logger), "/v1/roles/set", claim), session.ErrWriteConflict)
	})
	t.Run("roles-set/ErrInterestTopicsNotMerged", func(t *testing.T) {
		// The claim merges its role's lane topic only into a row the claimant registered.
		d := registered(t)
		subscribed(t, d, "notifications.team.example")
		raceInterestWrites(t, d.registry, 0)
		busOutage(t, post(roleSetHandler(d, "test-machine", logger), "/v1/roles/set", claim), store.ErrInterestTopicsNotMerged)
	})
	t.Run("roles-set/ErrInterestTopicsNotRemoved", func(t *testing.T) {
		// A claim naming if_claim_revision makes one try, so the claim another session lands first
		// leaves it unwritten, and its rollback removes the role's lane topic from the claimant's
		// row. The merge that wrote the topic in is spared.
		d := registered(t)
		subscribed(t, d, "notifications.team.example")
		raceInterestWrites(t, d.registry, 1)
		setRegistryRoleKV(t, d.registry, racedRoleKV{KeyValue: registryRoleKV(t, d.registry)})
		busOutage(t, post(roleSetHandler(d, "test-machine", logger), "/v1/roles/set",
			`{"session_id":"ses_raced","role":"raced","if_claim_revision":0}`), store.ErrInterestTopicsNotRemoved)
	})
	t.Run("writeBusUnavailable/ErrWriteConflict", func(t *testing.T) {
		err := fmt.Errorf("refresh role claimant registration: %w: session ses_raced", session.ErrWriteConflict)
		recorder := httptest.NewRecorder()
		writeBusUnavailable(recorder, err)
		if got, want := busOutage(t, recorder, session.ErrWriteConflict), busUnansweredPrefix+": "+err.Error(); got != want {
			t.Fatalf("writeBusUnavailable's error = %q, want its own message %q, the prefix said once", got, want)
		}
	})
}

// A registration, an interest and a role claim stored by a newer build carry a field this build
// does not know. A heartbeat (subscribe) and a role set through this build keep it in all three:
// the heartbeat in the claim it renews, renewed, the session's own claim naming no process, which
// a heartbeat stating none renews (store.Registry.RenewRoleClaims); the role set in the claim it
// takes, keeper. keeper is another session's claim until the role set, and no heartbeat of this
// session writes it, so it is checked after the role set alone.
func TestAHeartbeatAndARoleSetKeepFieldsThisBuildDoesNotKnow(t *testing.T) {
	t.Parallel()
	registry, sessions := setupSessionsTest(t, nil, nil)
	client := setupPublishTestClient(t)
	// The role set below lands, and a claim that lands hands its role over to its new holder
	// (runTakenRoleDrain), so these deps carry the delivery configuration that handover runs on. A
	// heartbeat asks for the session's own consumer, since the listener refuses a registration
	// without delivery.consumer (deliveryReasonNotRequested) unless its client reads its relay
	// subject unasked (readsUnaskedRelay), so they carry the session consumers too.
	d := withRoleClaimDrain(t, &listenerDeps{client: client, registry: registry, sessions: sessions, consumers: setupSessionConsumers(t, client)})
	const sessionID = "ses_newer_build"
	bucket := func(name string) nats.KeyValue {
		t.Helper()
		kv, err := client.JS().KeyValue(name)
		if err != nil {
			t.Fatalf("open %s: %v", name, err)
		}
		return kv
	}
	sessionKV, interestKV, roleKV := bucket(bus.SessionBucket), bucket(bus.InterestBucket), bucket(bus.RoleClaimBucket)
	// The registration names its key, a machine, a projects field and the moment it was written:
	// session.DecodeEntry refuses a record naming its key without any one of them as no
	// registration of it (session.ErrEntryUnbound), and this listener's cache holds no record it
	// refuses. The interest row names its key, a machine and that moment too: one naming no update
	// time is no row of its key (store's boundInterest), and a heartbeat replaces it.
	registered := time.Now().UnixMilli()
	for _, seed := range []struct {
		kv         nats.KeyValue
		key, value string
	}{
		{sessionKV, sessionID, fmt.Sprintf(`{"session_id":"ses_newer_build","port":0,"machine_id":"test-machine","dir":"/work","updated_at":%d,"projects":null,"future_field":"session"}`, registered)},
		{interestKV, sessionID, fmt.Sprintf(`{"session_id":"ses_newer_build","machine_id":"test-machine","dir":"/work","topics":["notifications.agent.ses_newer_build"],"updated_at":%d,"future_field":"interest"}`, registered)},
		{roleKV, "keeper", `{"holder_session_id":"ses_before","claimed_at":1,"future_field":"claim"}`},
		{roleKV, "renewed", fmt.Sprintf(`{"holder_session_id":"ses_newer_build","claimed_at":%d,"future_field":"renewed claim"}`, registered)},
	} {
		if _, err := seed.kv.Put(seed.key, []byte(seed.value)); err != nil {
			t.Fatalf("store a newer build's %s value: %v", seed.kv.Bucket(), err)
		}
	}
	waitFor(t, "the session cache to hold the newer build's registration", func() bool {
		_, err := sessions.Get(sessionID)
		return err == nil
	})
	// The heartbeat's renewal weighs the roles the role claim copy names for the session, renewed
	// among them once the copy holds its claim.
	waitFor(t, "the role claim copy to name the session as renewed's holder", func() bool {
		held, err := registry.RolesHeldBy(sessionID)
		return err == nil && slices.Contains(held, "renewed")
	})
	// kept reports each of the three records that lost the newer build's field: the session's
	// registration, its interest row and role's claim.
	kept := func(when, role, claimWant string) {
		t.Helper()
		for _, want := range []struct {
			kv        nats.KeyValue
			key, want string
		}{
			{sessionKV, sessionID, `"session"`},
			{interestKV, sessionID, `"interest"`},
			{roleKV, role, claimWant},
		} {
			entry, err := want.kv.Get(want.key)
			if err != nil {
				t.Fatalf("%s: read %s from %s: %v", when, want.key, want.kv.Bucket(), err)
			}
			var stored map[string]json.RawMessage
			if err := json.Unmarshal(entry.Value(), &stored); err != nil {
				t.Fatalf("%s: decode %s: %v", when, entry.Value(), err)
			}
			if got := string(stored["future_field"]); got != want.want {
				t.Errorf("%s: %s's future_field in %s = %q, want %s; stored %s", when, want.key, want.kv.Bucket(), got, want.want, entry.Value())
			}
		}
		if t.Failed() {
			t.FailNow()
		}
	}

	recorder := httptest.NewRecorder()
	subscribeHandler(d, "test-machine", logging.New("test")).ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe",
		strings.NewReader(`{"session_id":"ses_newer_build","topics":["notifications.team.example"],"dir":"/work","delivery":{"consumer":true,"epoch":"e"}}`)))
	if recorder.Code != http.StatusOK {
		t.Fatalf("heartbeat: status %d %s, want 200", recorder.Code, recorder.Body.String())
	}
	if claim, err := registry.RoleClaim(context.Background(), "renewed"); err != nil || claim.RenewedAt == 0 {
		t.Fatalf("renewed's claim after the heartbeat = %+v, %v; want the heartbeat's renewal written", claim, err)
	}
	kept("after a heartbeat", "renewed", `"renewed claim"`)

	recorder = httptest.NewRecorder()
	roleSetHandler(d, "test-machine", logging.New("test")).ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/roles/set",
		strings.NewReader(`{"session_id":"ses_newer_build","role":"keeper"}`)))
	if recorder.Code != http.StatusOK {
		t.Fatalf("role set: status %d %s, want 200", recorder.Code, recorder.Body.String())
	}
	kept("after a role set", "keeper", `"claim"`)
	if holder, err := registry.RoleHolder("keeper"); err != nil || holder != sessionID {
		t.Fatalf("keeper's holder after the role set = %q, %v; want %s", holder, err, sessionID)
	}
}
