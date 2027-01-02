package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/internal/logging"
	"github.com/cybermonklabs/legion/internal/testkit/cmdtest"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/listenertest"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

func TestAPodIsFirstReadyOnlyOnceEachFactIsProven(t *testing.T) {
	t.Parallel()
	t.Run("fresh naming unadmitted through a real start", firstReadyFreshStart)
	for _, copyName := range []string{"session", "interest"} {
		t.Run("unread "+copyName+" copy", func(t *testing.T) {
			held, release := newRelease(t)
			rig := newListRig(t, listRigOptions{release: map[string]<-chan struct{}{copyName: held}, receiving: "first-ready-" + copyName})
			other := rig.registry.Servable
			if copyName == "interest" {
				other = rig.sessions.Servable
			}
			testwait.Eventually(t, "control: the other copy to complete its first usable read", func() bool { return other() == nil })
			servable, ping, watchErr := rig.sessions.Servable, rig.sessions.Ping, rig.sessions.WatchErr
			if copyName == "interest" {
				servable, ping, watchErr = rig.registry.Servable, rig.registry.Ping, rig.registry.WatchErr
			}
			if servable() == nil || watchErr() != nil || ping() != nil {
				t.Fatal("the held copy must be unread while its watcher and bucket remain usable")
			}
			assertListRefilling(t, rig.get("/v1/sessions"))
			if copyName == "interest" {
				assertListRefilling(t, rig.get("/v1/interests/"))
			}
			if code, body := firstReadyRead(t, rig.get("/healthz")); code != http.StatusServiceUnavailable || body.Status != listenerwire.HealthStarting {
				t.Fatalf("/healthz before the %s copy's first read = %d %+v, want 503 starting", copyName, code, body)
			}
			release()
			rig.awaitServed(t, "control: both lists after the held first read completes")
			if code, body := firstReadyRead(t, rig.get("/healthz")); code != http.StatusOK {
				t.Fatalf("control: /healthz after both first reads = %d %+v, want 200", code, body)
			}
			if copyName == "session" {
				rig.sessions.Disconnected()
			} else {
				rig.registry.Disconnected()
			}
			rig.clock.Advance(staleBound + time.Second)
			assertListRefilling(t, rig.get("/v1/sessions"))
			if code, body := firstReadyRead(t, rig.get("/healthz")); code != http.StatusOK || body.Status == listenerwire.HealthStarting {
				t.Fatalf("a later loss of the %s copy reclosed readiness: %d %+v", copyName, code, body)
			}
		})
	}
	t.Run("each copy fact latches before the other is read", func(t *testing.T) {
		held, release := newRelease(t)
		rig := newListRig(t, listRigOptions{release: map[string]<-chan struct{}{"session": held}, receiving: "first-ready-separate-facts"})
		testwait.Eventually(t, "the interest copy's usable read", func() bool { return rig.registry.Servable() == nil })
		if code, _ := firstReadyRead(t, rig.get("/healthz")); code != http.StatusServiceUnavailable {
			t.Fatalf("/healthz with the session copy unread = %d, want 503", code)
		}
		rig.registry.Disconnected()
		rig.clock.Advance(staleBound + time.Second)
		assertListRefilling(t, rig.get("/v1/interests/"))
		release()
		testwait.Eventually(t, "the session copy's usable read", func() bool { return rig.sessions.Servable() == nil })
		if code, body := firstReadyRead(t, rig.get("/healthz")); code != http.StatusOK {
			t.Fatalf("a proven interest fact was forgotten while the session copy read: %d %+v", code, body)
		}
	})
	t.Run("lease fact requires holding or another live revision", func(t *testing.T) {
		rig := newReceiverRig(t, testnats.URL(t), leaseTestMachine, "pod-standby", nil, testReceiveTiming(), productionLeaseConfig())
		fake := newFakeLeaseClock()
		rig.lease.now = fake.now
		active := testLease(rig.lease.bucket(), "pod-active", productionLeaseConfig(), fake.now)
		active.step()
		if !active.Holding() {
			t.Fatal("control: the other pod did not take the lease")
		}
		get := firstReadyHealthz(t, openHealthzDeps(t, rig.client, rig.receiver))
		if code, body := get(); code != http.StatusServiceUnavailable || body.Status != listenerwire.HealthStarting {
			t.Fatalf("a lease never read admitted readiness: %d %+v", code, body)
		}
		rig.lease.step()
		if code, body := get(); code != http.StatusServiceUnavailable || body.Status != listenerwire.HealthStarting {
			t.Fatalf("one unchanged holder record admitted readiness: %d %+v", code, body)
		}
		active.step()
		rig.lease.step()
		if code, body := get(); code != http.StatusOK || body.Role != listenerwire.RoleStandby || body.ActiveInstance != "pod-active" {
			t.Fatalf("control: the other holder's advancing record did not admit the standby: %d %+v", code, body)
		}
		fake.advance(leaseTTL + time.Second)
		if code, body := get(); code != http.StatusOK || body.Status != listenerwire.HealthDegraded || body.ActiveInstance != "" {
			t.Fatalf("a later lease lapse reclosed readiness or named a stale holder: %d %+v", code, body)
		}
	})
	t.Run("holding once suffices while an old build binds", func(t *testing.T) {
		uri := testnats.URL(t)
		const machineID = "first-ready-old-binding"
		old, _ := durableHeldElsewhere(t, uri, bus.ListenerDurable(machineID))
		handle, _ := recordingHandler()
		rig := startReceiverRigOnHeldLeaseClock(t, uri, machineID, "pod-new", handle, testReceiveTiming(), productionLeaseConfig())
		rig.awaitState(t, receiveAwaitingBinding, 10*time.Second)
		awaitPushBound(t, old, rig.consumer, true, "control: the old build's binding to remain")
		if code, body := firstReadyHealthz(t, openHealthzDeps(t, rig.client, rig.receiver))(); code != http.StatusOK || body.Status != listenerwire.HealthDegraded || body.Role != listenerwire.RoleStandby || body.Receive != listenerwire.ReceiveAwaitingBinding {
			t.Fatalf("the holder waiting out the old build was not ready: %d %+v", code, body)
		}
	})
	t.Run("no lease has no lease fact", func(t *testing.T) {
		rig := newReceiverRig(t, testnats.URL(t), "first-ready-no-lease", "pod-only", nil, testReceiveTiming(), productionLeaseConfig())
		rig.receiver.lease.Store(nil)
		if code, body := firstReadyHealthz(t, openHealthzDeps(t, rig.client, rig.receiver))(); code != http.StatusOK || body.Role != listenerwire.RoleStandby || body.Lease != listenerwire.LeaseUnavailable {
			t.Fatalf("a no-lease standby was held unready or made active: %d %+v", code, body)
		}
	})
	t.Run("a selection read error is not an admission", firstReadySelectionReadError)
}

func firstReadyFreshStart(t *testing.T) {
	_, uri := testnats.Start(t)
	listenertest.Provision(t, uri, nil)
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	js, err := jetstream.New(admin)
	if err != nil {
		t.Fatal(err)
	}
	ctx := testwait.Context(t)
	kv, err := js.CreateKeyValue(ctx, consumernames.SessionBucketConfig(1))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kv.Get(ctx, consumernames.SentinelKey); !errors.Is(err, jetstream.ErrKeyNotFound) {
		t.Fatalf("control: the sentinel must be absent: %v", err)
	}
	proxy := testnats.StartProxy(t, uri)
	held := proxy.Withhold("$JS.API.STREAM.INFO.KV_"+bus.DPoPProofBucket, "")
	defer held.Release()
	listener := startListenerProcessAsIs(t, cmdtest.Build(t, "envoy-listener"), proxy.URL(), "first-ready-fresh", "ENVOY_CONSUMER_NAMES=fresh")
	testwait.Receive(t, "the spent-proof startup hold", held.Held())
	code, raw := callListener(t, listener.port, http.MethodGet, "/healthz", "")
	var health listenerwire.Health
	if err := json.Unmarshal([]byte(raw), &health); err != nil {
		t.Fatal(err)
	}
	if code != http.StatusServiceUnavailable || health.Status != listenerwire.HealthNotReady || health.Reason != "absent" {
		t.Fatalf("/healthz during the held start = %d %s, want 503 not_ready naming the absent sentinel", code, raw)
	}
	held.Release()
	listener.WaitForOutput(t, "envoy-listener ready (NATS connected)")
	if code, raw := callListener(t, listener.port, http.MethodGet, "/v1/sessions", ""); code != http.StatusOK {
		t.Fatalf("control: /v1/sessions after startup = %d %s, want 200", code, raw)
	}
	if code, raw := callListener(t, listener.port, http.MethodPost, "/v1/interests/subscribe", consumerRegistration("ses_first_ready_absent", "epoch-1")); code != http.StatusServiceUnavailable {
		t.Fatalf("registration with no usable sentinel = %d %s, want 503", code, raw)
	}
	code, raw = callListener(t, listener.port, http.MethodGet, "/healthz", "")
	health = listenerwire.Health{}
	if err := json.Unmarshal([]byte(raw), &health); err != nil {
		t.Fatal(err)
	}
	if code != http.StatusServiceUnavailable || health.Status != listenerwire.HealthNotReady || health.Reason != "absent" {
		t.Fatalf("/healthz after startup with the sentinel absent = %d %s, want 503 not_ready", code, raw)
	}
	writeSentinel(consumernames.SessionFamily)(t, admin)
	testwait.Until(t, "control: repairing the sentinel to admit readiness", func() (string, bool) {
		code, raw = callListener(t, listener.port, http.MethodGet, "/healthz", "")
		return fmt.Sprintf("%d %s", code, raw), code == http.StatusOK
	})
	if code, raw := callListener(t, listener.port, http.MethodPost, "/v1/interests/subscribe", consumerRegistration("ses_first_ready_sound", "epoch-1")); code != http.StatusOK {
		t.Fatalf("control: registration after sentinel repair = %d %s, want 200", code, raw)
	}
	if err := kv.Delete(ctx, consumernames.SentinelKey); err != nil {
		t.Fatal(err)
	}
	if code, raw := callListener(t, listener.port, http.MethodPost, "/v1/interests/subscribe", consumerRegistration("ses_first_ready_lost", "epoch-1")); code != http.StatusServiceUnavailable {
		t.Fatalf("registration after the sentinel is lost = %d %s, want 503", code, raw)
	}
	code, raw = callListener(t, listener.port, http.MethodGet, "/healthz", "")
	health = listenerwire.Health{}
	if err := json.Unmarshal([]byte(raw), &health); err != nil {
		t.Fatal(err)
	}
	if code != http.StatusOK || health.Status != listenerwire.HealthDegraded || !strings.Contains(health.Error, consumernames.SessionBucket) {
		t.Fatalf("a later loss of selection admission reclosed readiness: %d %s", code, raw)
	}
}

func firstReadySelectionReadError(t *testing.T) {
	seed, public := testnats.User(t)
	granted := testnats.GrantedUsersConfig(testnats.StaticUser{NKey: public, Publish: []string{">"}, Subscribe: []string{">"}})
	server, uri := testnats.StartConfig(t, granted, []string{"-js"}, false)
	rig := newReceiverRigAs(t, uri, uri, seed, "first-ready-selection-error", "pod-only", nil, testReceiveTiming(), productionLeaseConfig(), bus.WithConsumerNames(consumernames.ModeFresh))
	if _, err := consumernames.CreateSessionBucket(testwait.Context(t), rig.client.Connection(), bustest.ConnRequester{Conn: rig.client.Connection()}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}); err != nil {
		t.Fatal(err)
	}
	fake := newFakeLeaseClock()
	rig.lease.now = fake.now
	rig.lease.step()
	deps := openHealthzDeps(t, rig.client, rig.receiver)
	delivery, err := connectSessionDelivery([]string{uri}, bus.SessionConsumerInactiveThreshold, rig.client, logging.NewWithWriter("test", io.Discard),
		heldClient(t, bus.WithConsumerNames(consumernames.ModeFresh), bus.WithEnvironment(testnats.SeedOnly(seed)))...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(delivery.close)
	deps.consumers = delivery
	get := firstReadyHealthz(t, deps)
	if err := server.Reload(t, publishDeniedConfig(public, "$JS.API.STREAM.MSG.GET.KV_"+consumernames.SessionBucket)); err != nil {
		t.Fatal(err)
	}
	if code, body := get(); code != http.StatusServiceUnavailable || body.Status != listenerwire.HealthStarting || !strings.Contains(body.Error, consumernames.SessionBucket) {
		t.Fatalf("a selection State error admitted readiness: %d %+v", code, body)
	}
	if err := server.Reload(t, granted); err != nil {
		t.Fatal(err)
	}
	if code, body := get(); code != http.StatusOK {
		t.Fatalf("control: an admitted selection left the pod unready: %d %+v", code, body)
	}
	if err := server.Reload(t, publishDeniedConfig(public, "$JS.API.STREAM.MSG.GET.KV_"+consumernames.SessionBucket)); err != nil {
		t.Fatal(err)
	}
	if code, body := get(); code != http.StatusOK {
		t.Fatalf("a selection read error reclosed proven readiness: %d %+v", code, body)
	}
}

func firstReadyHealthz(t *testing.T, deps *listenerDeps) func() (int, listenerwire.Health) {
	t.Helper()
	var state atomic.Pointer[listenerDeps]
	state.Store(deps)
	handler := healthzHandler(&state, nil, nil, nil)
	return func() (int, listenerwire.Health) {
		t.Helper()
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		return firstReadyRead(t, recorder.Result())
	}
}

func firstReadyRead(t *testing.T, response *http.Response) (int, listenerwire.Health) {
	t.Helper()
	defer response.Body.Close()
	var body listenerwire.Health
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
		t.Fatalf("read /healthz (%d): %v", response.StatusCode, err)
	}
	return response.StatusCode, body
}
