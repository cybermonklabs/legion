package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// /readyz, the path a load balancer's health check reads, takes no credential and answers 503
// "starting" while the /v1 gate is closed, and while it is open but its dependencies are not yet
// published, and 200 "serving" once both are and the bus answers: a starting listener is unhealthy
// to the balancer until /v1 serves, where /healthz answers it 200 "starting" from its first answer.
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
	client, err := bus.Connect([]string{testnats.URL(t)}, heldClient(t, bus.WithName(t.Name()))...)
	if err != nil {
		t.Fatalf("connect the listener's bus: %v", err)
	}
	t.Cleanup(client.Close)
	served.Store(holdRouteBounds(&listenerDeps{client: client}))
	if got := get(); got != (readyzAnswer{code: http.StatusOK, status: "serving"}) {
		t.Errorf("/readyz once /v1 is open and its bus answers = %+v, want 200 serving", got)
	}
}

// Once /v1 is open, /readyz's bus check is one core PING on the listener's connection
// (busAnswers). A server that stops answering while the connection stays CONNECTED, as a frozen
// one leaves it, must get /readyz's 503 "unavailable" with "nats unavailable" at healthzBudget, so
// a load balancer takes the replica out of its backends.
//
// /readyz's budget is armed on the listener's clock (listenerDeps.clock), a fake here, as the one
// deadline, due exactly at the request's arrival plus healthzBudget, and the 503 comes once the
// fake reaches it. A budget armed on the machine's own clock arms nothing on the fake, and a
// shorter or a longer one is a deadline at another moment; either fails the row. The negative
// control is /readyz on the same rig before the freeze: 200 serving.
func TestHealthzReadyzAnswersAFrozenBus503AtItsBudget(t *testing.T) {
	t.Parallel()
	server, uri := testnats.Start(t)
	client, err := bus.Connect([]string{uri}, heldClient(t, bus.WithName(t.Name()))...)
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

	// Cleanups run last-in first-out, so the thaw precedes the client's Close.
	t.Cleanup(server.Freeze(t))
	budgetEnd := fake.Now().Add(healthzBudget)
	answered := serve()
	armed := fake.AwaitArmed(t, "the /readyz budget", 1)
	if len(armed) != 1 || !armed[0].Equal(budgetEnd) {
		t.Fatalf("/readyz with the bus frozen armed %v on the listener's clock, want its budget alone, due at its arrival plus %s: %v", armed, healthzBudget, budgetEnd)
	}
	fake.Set(budgetEnd.Add(-time.Nanosecond))
	select {
	case early := <-answered:
		t.Fatalf("/readyz answered %d one nanosecond before its budget ended: %s", early.Code, early.Body.String())
	default:
	}
	fake.Set(budgetEnd)
	want := readyzAnswer{code: http.StatusServiceUnavailable, status: "unavailable", err: "nats unavailable"}
	if got := readReadyz(t, testwait.Receive(t, "/readyz with the bus frozen to answer at its budget", answered).Result()); got != want {
		t.Fatalf("/readyz with the bus frozen = %+v, want 503 unavailable with the error %q", got, want.err)
	}
}
