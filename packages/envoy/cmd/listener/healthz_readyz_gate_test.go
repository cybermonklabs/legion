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

// Once /v1 is open, /readyz's bus check is one core PING on the listener's connection
// (busAnswers), bounded by healthzBudget armed on the listener's clock (listenerDeps.clk), as
// /healthz's is. A server that stops answering while the connection stays CONNECTED, as a frozen
// one leaves it, must get /readyz's 503 "unavailable" with "nats unavailable" at that budget, so a
// load balancer takes the replica out of its backends. The negative control is /readyz on the same
// rig before the freeze: 200 serving.
//
// The budget is armed on the listener's clock, a fake here: the request starts, the budget is
// armed, and /readyz has not answered; the fake then moves to the request's arrival plus
// healthzBudget, and the 503 must come there. A budget armed on the machine's own clock arms
// nothing on the fake, which fails the row waiting for it; one armed past that moment is still
// pending after the move, which fails the row naming the 503 that did not come.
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

	// Cleanups run last-in first-out, so the thaw precedes the client's Close.
	t.Cleanup(server.Freeze(t))
	arrived := fake.Now()
	answered := serve()
	armed := fake.AwaitArmed(t, "the /readyz budget", 1)
	select {
	case early := <-answered:
		t.Fatalf("/readyz with the bus frozen answered %+v with its budget armed at %v and the fake not moved, want no answer before the budget ends", readReadyz(t, early.Result()), armed)
	default:
	}
	budgetEnd := arrived.Add(healthzBudget)
	fake.Set(budgetEnd)
	if pending := fake.Armed(); len(pending) > 0 {
		t.Fatalf("/readyz with the bus frozen gave no 503 at its budget, %s past its arrival (%s): its deadline is still armed at %v - a bus that stopped answering must be reported inside the budget",
			healthzBudget, budgetEnd, pending)
	}
	want := readyzAnswer{code: http.StatusServiceUnavailable, status: "unavailable", err: "nats unavailable"}
	if got := readReadyz(t, testwait.Receive(t, "/readyz with the bus frozen to answer at its budget", answered).Result()); got != want {
		t.Fatalf("/readyz with the bus frozen = %+v, want 503 unavailable with the error %q", got, want.err)
	}
}
