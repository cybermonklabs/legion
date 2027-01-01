package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cistore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/nats-io/nats.go/jetstream"
)

func TestHealthzReadyzAnswers503UntilTheV1GateOpens(t *testing.T) {
	t.Parallel()
	gate := newStartingGate("v1", logging.NewWithWriter("test-machine", io.Discard))
	var served atomic.Pointer[listenerDeps]
	handler := readyzHandler(gate, &served)
	get := func() readyzAnswer {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/readyz", nil))
		return readReadyz(t, recorder.Result())
	}
	if got := get(); got != (readyzAnswer{code: http.StatusServiceUnavailable, status: "starting"}) {
		t.Errorf("/readyz while /v1 is closed = %+v, want 503 starting", got)
	}
	gate.open(http.NewServeMux())
	if got := get(); got != (readyzAnswer{code: http.StatusServiceUnavailable, status: "starting"}) {
		t.Errorf("/readyz once the gate is open, before /v1's dependencies are published = %+v, want 503 starting", got)
	}
	client, err := bus.Connect([]string{testnats.URL(t)}, bus.WithName(t.Name()))
	if err != nil {
		t.Fatalf("connect the listener's bus: %v", err)
	}
	t.Cleanup(client.Close)
	served.Store(&listenerDeps{client: client})
	if got := get(); got != (readyzAnswer{code: http.StatusOK, status: "serving"}) {
		t.Errorf("/readyz once /v1 is open and its bus answers = %+v, want 200 serving", got)
	}
}

func TestHealthzReadyzAnswers503UntilTheSessionListServesOnceAndThenStaysServingThroughARefill(t *testing.T) {
	t.Parallel()
	for _, held := range []string{"session", "interest"} {
		t.Run(held+" copy", func(t *testing.T) {
			t.Parallel()
			hold, release := newRelease(t)
			rig := newListRig(t, listRigOptions{release: map[string]<-chan struct{}{held: hold}})
			copies := map[string]countedCopy{"session": rig.sessions, "interest": rig.registry}
			other := "interest"
			if held == "interest" {
				other = "session"
			}
			testwait.Until(t, "the "+other+" copy's first read", func() (error, bool) {
				err := copies[other].Servable()
				return err, err == nil
			})
			if err := copies[held].Servable(); err == nil {
				t.Fatalf("the %s copy is servable with its first read held, so this test covers nothing", held)
			}
			gate := newStartingGate("v1", logging.NewWithWriter("test-machine", io.Discard))
			gate.open(http.NewServeMux())
			var served atomic.Pointer[listenerDeps]
			served.Store(&listenerDeps{client: rig.client, registry: rig.registry, sessions: rig.sessions})
			handler := readyzHandler(gate, &served)
			get := func() readyzAnswer {
				recorder := httptest.NewRecorder()
				handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/readyz", nil))
				return readReadyz(t, recorder.Result())
			}
			serving := readyzAnswer{code: http.StatusOK, status: "serving"}

			assertListRefilling(t, rig.get("/v1/sessions"))
			if got, want := get(), (readyzAnswer{code: http.StatusServiceUnavailable, status: "starting", err: "session list refilling"}); got != want {
				t.Fatalf("/readyz with /v1 open and the bus answering while the %s copy has no first read = %+v, want %+v", held, got, want)
			}

			release()
			rig.awaitServed(t, "the session list once the "+held+" copy completed its first read")
			if got := get(); got != serving {
				t.Fatalf("/readyz once the session list serves = %+v, want %+v", got, serving)
			}

			copies[held].Disconnected()
			rig.clock.Advance(staleBound + time.Second)
			if err := copies[held].Servable(); err == nil {
				t.Fatalf("the %s copy is still servable past its stale bound, so the refill below covers nothing", held)
			}
			assertListRefilling(t, rig.get("/v1/sessions"))
			if got := get(); got != serving {
				t.Fatalf("/readyz of a listener that served while its %s copy refills = %+v, want %+v", held, got, serving)
			}
		})
	}
}

func TestHealthzReadyzAnswers503UntilTheCICacheServesOnceAndThenStaysServingThroughARefill(t *testing.T) {
	t.Parallel()
	client, err := bus.Connect([]string{testnats.URL(t)}, bus.WithName(t.Name()))
	if err != nil {
		t.Fatalf("connect the listener's bus: %v", err)
	}
	t.Cleanup(client.Close)
	bustest.Fixture(client.Conn)
	logger := logging.NewWithWriter("test-machine", io.Discard)
	ci, err := cistore.Open(testwait.Context(t), client.Conn, logger)
	if err != nil {
		t.Fatalf("open the CI store: %v", err)
	}
	t.Cleanup(ci.StopWatch)
	hold, release := newRelease(t)
	watchClock := &listenerClock{now: time.Now()}
	replaceWatcher(t, ci, "watcher", "cistore", func(kv jetstream.KeyValue) jetstream.KeyValue { return heldScanKV{KeyValue: kv, release: hold} },
		kvwatch.WithNow(watchClock.Now), kvwatch.WithRequestWait(untilGiveUp(t)))
	gate := newStartingGate("v1", logger)
	gate.open(http.NewServeMux())
	var served atomic.Pointer[listenerDeps]
	served.Store(&listenerDeps{client: client, ciStore: ci})
	handler := readyzHandler(gate, &served)
	get := func() readyzAnswer {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/readyz", nil))
		return readReadyz(t, recorder.Result())
	}
	serving := readyzAnswer{code: http.StatusOK, status: "serving"}

	if ci.CacheServable() {
		t.Fatal("the CI cache is servable with its first fill held, so this test covers nothing")
	}
	if got, want := get(), (readyzAnswer{code: http.StatusServiceUnavailable, status: "starting", err: "ci cache refilling"}); got != want {
		t.Fatalf("/readyz with /v1 open and the bus answering before the CI cache's first fill = %+v, want %+v", got, want)
	}

	release()
	testwait.Eventually(t, "the CI cache's first fill", ci.CacheServable)
	if got := get(); got != serving {
		t.Fatalf("/readyz once the CI cache serves = %+v, want %+v", got, serving)
	}

	ci.Disconnected()
	watchClock.Advance(staleBound + time.Second)
	if ci.CacheServable() {
		t.Fatal("the CI cache is still servable past its stale bound, so the refill below covers nothing")
	}
	if got := get(); got != serving {
		t.Fatalf("/readyz of a listener that served while its CI cache refills = %+v, want %+v", got, serving)
	}
}

func TestHealthzReadyzLatchesTheSessionListOnlyOnA200ThatFindsItServable(t *testing.T) {
	t.Parallel()
	refilling := readyzAnswer{code: http.StatusServiceUnavailable, status: "starting", err: "session list refilling"}
	start := func(t *testing.T) (*listRig, *clocktest.Fake, func() <-chan *httptest.ResponseRecorder) {
		t.Helper()
		rig := newListRig(t, listRigOptions{})
		rig.awaitServed(t, "both lists once their copies completed their first reads")
		gate := newStartingGate("v1", logging.NewWithWriter("test-machine", io.Discard))
		gate.open(http.NewServeMux())
		fake := clocktest.New(time.Unix(0, 0))
		var served atomic.Pointer[listenerDeps]
		served.Store(&listenerDeps{client: rig.client, registry: rig.registry, sessions: rig.sessions, clock: fake})
		handler := readyzHandler(gate, &served)
		return rig, fake, func() <-chan *httptest.ResponseRecorder {
			return routeAnswer(t, handler, httptest.NewRequest(http.MethodGet, "/readyz", nil))
		}
	}
	staleSessions := func(t *testing.T, rig *listRig) {
		t.Helper()
		rig.sessions.Disconnected()
		rig.clock.Advance(staleBound + time.Second)
		if err := rig.sessions.Servable(); err == nil {
			t.Fatal("the session copy is still servable past its stale bound, so this case covers nothing")
		}
		assertListRefilling(t, rig.get("/v1/sessions"))
	}

	t.Run("after a probe the bus failed", func(t *testing.T) {
		t.Parallel()
		rig, fake, probe := start(t)
		resume := rig.server.Freeze(t)
		t.Cleanup(resume)
		budgetEnd := fake.Now().Add(healthzBudget)
		answered := probe()
		fake.AwaitArmed(t, "the first /readyz budget", 1)
		fake.Set(budgetEnd)
		unavailable := readyzAnswer{code: http.StatusServiceUnavailable, status: "unavailable", err: "nats unavailable"}
		if got := readReadyz(t, testwait.Receive(t, "the first /readyz with the bus frozen", answered).Result()); got != unavailable {
			t.Fatalf("the first /readyz with the bus frozen = %+v, want %+v", got, unavailable)
		}
		staleSessions(t, rig)
		resume()
		if got := readReadyz(t, testwait.Receive(t, "/readyz once the bus answers", probe()).Result()); got != refilling {
			t.Fatalf("/readyz once the bus answers, after a probe that answered 503 and a session copy that turned stale = %+v, want %+v", got, refilling)
		}
	})

	t.Run("whose session copy turned stale while it waited for the bus", func(t *testing.T) {
		t.Parallel()
		rig, fake, probe := start(t)
		resume := rig.server.Freeze(t)
		t.Cleanup(resume)
		answered := probe()
		fake.AwaitArmed(t, "the /readyz budget", 1)
		staleSessions(t, rig)
		resume()
		if got := readReadyz(t, testwait.Receive(t, "/readyz once the bus answers", answered).Result()); got != refilling {
			t.Fatalf("/readyz whose session copy turned stale while it waited for the bus = %+v, want %+v", got, refilling)
		}
	})
}

func TestHealthzReadyzAnswersAFrozenBus503AtItsBudget(t *testing.T) {
	t.Parallel()
	server, uri := testnats.Start(t)
	client, err := bus.Connect([]string{uri}, bus.WithName(t.Name()))
	if err != nil {
		t.Fatalf("connect the listener's bus through the server's relay: %v", err)
	}
	t.Cleanup(client.Close)
	gate := newStartingGate("v1", logging.NewWithWriter("test-machine", io.Discard))
	gate.open(http.NewServeMux())
	fake := clocktest.New(time.Unix(0, 0))
	var served atomic.Pointer[listenerDeps]
	served.Store(&listenerDeps{client: client, clock: fake})
	handler := readyzHandler(gate, &served)
	serve := func() <-chan *httptest.ResponseRecorder {
		return routeAnswer(t, handler, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	}
	if got := readReadyz(t, testwait.Receive(t, "/readyz with the bus answering", serve()).Result()); got != (readyzAnswer{code: http.StatusOK, status: "serving"}) {
		t.Fatalf("/readyz with the bus answering = %+v, want 200 serving", got)
	}

	t.Cleanup(server.Freeze(t))
	budgetEnd := fake.Now().Add(healthzBudget)
	answered := serve()
	armed := fake.AwaitArmed(t, "the /readyz budget", 1)
	if len(armed) != 1 || !armed[0].Equal(budgetEnd) {
		t.Fatalf("/readyz with the bus frozen armed %v on the listener's clock, want its budget alone, due at its arrival plus %s: %v", armed, healthzBudget, budgetEnd)
	}
	fake.Set(budgetEnd)
	want := readyzAnswer{code: http.StatusServiceUnavailable, status: "unavailable", err: "nats unavailable"}
	if got := readReadyz(t, testwait.Receive(t, "/readyz with the bus frozen to answer at its budget", answered).Result()); got != want {
		t.Fatalf("/readyz with the bus frozen = %+v, want 503 unavailable with the error %q", got, want.err)
	}
}
