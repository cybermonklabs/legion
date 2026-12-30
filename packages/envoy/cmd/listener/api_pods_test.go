package main

import (
	"context"
	"encoding/json"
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
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestARoleSetForAClaimantLastSeenPastTheGoneHorizonIsGrantedAsAtTheBase(t *testing.T) {
	t.Parallel()
	claim := func(d *listenerDeps, sessionID, role string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		roleSetHandler(d, "test-machine", logging.New("test")).ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/roles/set",
			strings.NewReader(fmt.Sprintf(`{"session_id":%q,"role":%q}`, sessionID, role))))
		return recorder
	}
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

}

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

type racedSessionKV struct {
	nats.KeyValue
}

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

func raceSessionWrites(t *testing.T, delivery *sessionDelivery, sessions *session.SessionRegistry) {
	t.Helper()
	swapSessionBucket(t, delivery, sessions, func(kv nats.KeyValue) nats.KeyValue {
		return racedSessionKV{KeyValue: kv}
	})
}

type racedInterestKV struct {
	nats.KeyValue
	spared *atomic.Int64
}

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

type racedRoleKV struct {
	nats.KeyValue
}

func (kv racedRoleKV) Update(key string, value []byte, last uint64) (uint64, error) {
	kv.race(key)
	return kv.KeyValue.Update(key, value, last)
}

func (kv racedRoleKV) race(key string) {
	claim := fmt.Sprintf(`{"holder_session_id":"ses_racer","claimed_at":%d}`, time.Now().UnixMilli())
	_, _ = kv.KeyValue.Put(key, []byte(claim))
}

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
	if !strings.HasPrefix(refusal.Error, busUnansweredPrefix+": ") || !strings.Contains(refusal.Error, session.ErrWriteConflict.Error()) ||
		refusal.Code != listenerwire.CodeStoreConflict {
		t.Fatalf("the refusal reads %q with code %q, want it to open with %q, name the write conflict (%q) and carry the code %s",
			refusal.Error, refusal.Code, busUnansweredPrefix+": ", session.ErrWriteConflict, listenerwire.CodeStoreConflict)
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

func TestALostWriteAnswersA503ThatDeployedClientsReadAsABusOutage(t *testing.T) {
	t.Parallel()
	busOutage := func(t *testing.T, recorder *httptest.ResponseRecorder, lost error, code string) string {
		t.Helper()
		var answer listenerwire.APIError
		if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
			t.Fatalf("decode the answer %s: %v", recorder.Body.String(), err)
		}
		if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Retry-After") != "1" ||
			!strings.HasPrefix(answer.Error, busUnansweredPrefix+": ") || !strings.Contains(answer.Error, lost.Error()) ||
			answer.Code != code {
			t.Fatalf("status %d, Retry-After %q, error %q, code %q; want 503, Retry-After 1, an error that opens with %q and names %q, and the code %s",
				recorder.Code, recorder.Header().Get("Retry-After"), answer.Error, answer.Code, busUnansweredPrefix+": ", lost, code)
		}
		return answer.Error
	}
	post := func(handler http.Handler, path, body string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
		return recorder
	}
	registered := func(t *testing.T) *listenerDeps {
		t.Helper()
		_, d := trailingListeners(t)
		onStillClock(d, clocktest.New(time.Now()))
		if err := d.sessions.Put("ses_raced", session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
			t.Fatalf("register ses_raced: %v", err)
		}
		return d
	}
	subscribed := func(t *testing.T, d *listenerDeps, topics ...string) {
		t.Helper()
		if _, err := d.registry.Upsert(store.Interest{SessionID: "ses_raced", MachineID: "test-machine"}, topics); err != nil {
			t.Fatalf("store ses_raced's interest row: %v", err)
		}
	}
	logger := logging.New("test")
	const claim = `{"session_id":"ses_raced","role":"raced"}`

	t.Run("subscribe/ErrWriteConflict", func(t *testing.T) {
		_, d := trailingListeners(t)
		d.consumers = setupSessionConsumers(t, d.client)
		raceSessionWrites(t, d.consumers, d.sessions)
		onStillClock(d, clocktest.New(time.Now()))
		busOutage(t, post(subscribeHandler(d, "test-machine", logger), "/v1/interests/subscribe",
			`{"session_id":"ses_raced","topics":["notifications.team.example"],"dir":"/work","delivery":{"consumer":true,"epoch":"e"}}`),
			session.ErrWriteConflict, listenerwire.CodeStoreConflict)
	})
	t.Run("unsubscribe/ErrInterestTopicsNotRemoved", func(t *testing.T) {
		_, d := trailingListeners(t)
		onStillClock(d, clocktest.New(time.Now()))
		subscribed(t, d, "notifications.team.kept", "notifications.team.leaving")
		raceInterestWrites(t, d.registry, 0)
		routes := http.NewServeMux()
		registerV1Routes(routes, d, "test-machine", logger)
		busOutage(t, post(routes, "/v1/interests/unsubscribe", `{"session_id":"ses_raced","topics":["notifications.team.leaving"]}`),
			store.ErrInterestTopicsNotRemoved, listenerwire.CodeStoreConflict)
	})
	t.Run("roles-set/ErrInterestTopicsNotMerged", func(t *testing.T) {
		d := registered(t)
		subscribed(t, d, "notifications.team.example")
		raceInterestWrites(t, d.registry, 0)
		busOutage(t, post(roleSetHandler(d, "test-machine", logger), "/v1/roles/set", claim), store.ErrInterestTopicsNotMerged, listenerwire.CodeStoreConflict)
	})
	t.Run("roles-set/ErrInterestTopicsNotRemoved", func(t *testing.T) {
		d := registered(t)
		subscribed(t, d, "notifications.team.example")
		raceInterestWrites(t, d.registry, 1)
		setRegistryRoleKV(t, d.registry, racedRoleKV{KeyValue: registryRoleKV(t, d.registry)})
		// The claim itself lost to the raced revision, so the answer names the claim's own cause
		// before the rollback's lost write.
		busOutage(t, post(roleSetHandler(d, "test-machine", logger), "/v1/roles/set",
			`{"session_id":"ses_raced","role":"raced","if_claim_revision":0}`), store.ErrInterestTopicsNotRemoved, listenerwire.CodeRoleClaimNotWritten)
	})
	t.Run("writeBusUnavailable/ErrWriteConflict", func(t *testing.T) {
		err := fmt.Errorf("refresh role claimant registration: %w: session ses_raced", session.ErrWriteConflict)
		recorder := httptest.NewRecorder()
		writeBusUnavailable(recorder, err)
		if got, want := busOutage(t, recorder, session.ErrWriteConflict, listenerwire.CodeStoreConflict), busUnansweredPrefix+": "+err.Error(); got != want {
			t.Fatalf("writeBusUnavailable's error = %q, want its own message %q, the prefix said once", got, want)
		}
	})
}

func TestAHeartbeatAndARoleSetKeepFieldsThisBuildDoesNotKnow(t *testing.T) {
	t.Parallel()
	registry, sessions := setupSessionsTest(t, nil, nil)
	client := setupPublishTestClient(t)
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
	waitFor(t, "the role claim copy to name the session as renewed's holder", func() bool {
		held, err := registry.RolesHeldBy(sessionID)
		return err == nil && slices.Contains(held, "renewed")
	})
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
