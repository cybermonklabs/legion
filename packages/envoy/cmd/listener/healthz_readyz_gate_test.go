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
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
