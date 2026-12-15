package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// leasedPassLease is the lease the test's pass runs under, the delivery reconcile's, taken on the
// lease connection the server reserves for that loop.
const leasedPassLease = "delivery-reconcile"

// A leased pass holds its lease's database connection for the whole pass (duty.Exclusive). A pass
// that binds a KV handle on the publisher's own connection waits for nats.go's connection lock, so
// one that starts while a socket write of the publisher takes no byte waits behind that write with
// the lease connection held, and the pool's close at shutdown (closePool) waits for every
// connection in use for as long as the database answers. The shutdown must still end by its exit
// deadline, so the two NATS closes fit inside stopGrace.
func TestDispatchShutdownEndsByTheExitDeadlineWhileALeasedPassWaitsOnTheStalledPublisher(t *testing.T) {
	// Not parallel: it holds the shutdown to its exit deadline, a wall-clock bound load could break.
	testnats.RequireSocketQueues(t)
	database := storetest.Open(t)
	_, url := testnats.Start(t)
	hold := testnats.StartHandshakeHold(t, url)
	publisher := connectDispatchPublisher(t, url, hold.URL())
	leaseCallers, err := database.Pool.Leases()
	if err != nil {
		t.Fatalf("open the lease pool: %v", err)
	}
	passLeases, err := leaseCallers.For("delivery reconcile")
	if err != nil {
		t.Fatalf("reserve the delivery reconcile's lease connection: %v", err)
	}
	hold.HoldStalledWrite(t, publisher.Connection())
	if t.Failed() {
		return
	}

	// The signal's context: main runs its leased loops and its serving on one.
	ctx, signal := context.WithCancel(t.Context())
	defer signal()
	passes, passed := make(chan uint64, 1), make(chan struct{})
	go func() {
		defer close(passed)
		duty.Exclusive(ctx, nil, passLeases, leasedPassLease, time.Now(), time.Minute, func(context.Context) {
			passes <- goroutinetest.ID()
			// A KV bind on the publisher's own JetStream context, which sends its stream info
			// request on the publisher's connection.
			_, _ = publisher.JS().KeyValue(bus.RoleClaimBucket)
		})
	}()
	pass := testwait.Receive(t, "the leased pass to start under its lease", passes)
	// Read where this pass waits: its KV bind (nats.go's KeyValue) still in its call, which sends
	// its stream info request on the publisher's connection. RequireLockHeld below then shows that
	// the stalled write holds the connection lock that send needs, and the write was stalled before
	// the pass started, so the pass waits behind that write and does not merely start slowly. Each
	// reading dumps every goroutine, so it is asked every 100 ms rather than at the package's pace.
	trace := testwait.UntilPolling(t, 100*time.Millisecond, "the leased pass to wait in its KV bind behind the stalled publisher", func() (string, bool) {
		select {
		case <-passed:
			t.Fatal("the leased pass returned with the publisher's write still stalled")
		default:
		}
		waiting := traceOf(goroutinetest.Traces(), pass)
		return waiting, strings.Contains(waiting, "nats-io/nats.go.(*js).KeyValue")
	})
	testnats.RequireLockHeld(t, publisher.Connection())
	if held, err := duty.LeaseHeld(t.Context(), database.Pool, leasedPassLease); err != nil || !held {
		t.Fatalf("the leased pass's lease held = %t, %v; want it held while the pass runs", held, err)
	}
	t.Logf("the leased pass waits behind the stalled write under its lease:\n%s", trace)

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	server := &http.Server{Handler: http.NotFoundHandler()}
	service := docs.New(docs.Deps{Store: database, Events: events.NewBroker()})
	type stopped struct {
		deadline time.Time
		err      error
		at       time.Time
	}
	ids, armed, returned := make(chan uint64, 1), make(chan time.Time, 1), make(chan stopped, 1)
	signal()
	go func() {
		ids <- goroutinetest.ID()
		// serveUntilStopped arms its exit deadline (armExit) before it returns, so armed holds it.
		err := serveUntilStopped(ctx, signal, server, listener, service, database.Pool,
			func(deadline time.Time) { armed <- deadline }, func() {}, func() {}, func() {}, noAfterDrain, nil, nil, httpDrainBeforeDocuments, shutdownProbes(0))
		at := time.Now()
		returned <- stopped{<-armed, err, at}
	}()
	shutdown := testwait.Receive(t, "the shutdown to start", ids)
	// The shutdown's result has no bound of the test's own; got.at still measures the product's
	// exit deadline.
	select {
	case got := <-returned:
		if got.err != nil {
			t.Fatalf("serve returned %v", got.err)
		}
		if late := got.at.Sub(got.deadline); late > time.Second {
			t.Fatalf("the shutdown returned %s after its exit deadline, leaving the NATS closes less than their reserve", late.Round(time.Millisecond))
		}
	case <-testwait.Context(t).Done():
		t.Fatalf("the shutdown had not returned after the signal with a leased pass waiting on the stalled publisher under its lease: "+
			"the NATS closes then run past stopGrace (%s), when the runtime kills Dispatch. The shutdown waits in:\n%s", stopGrace, traceOf(goroutinetest.Traces(), shutdown))
	}
}

// traceOf is the trace in traces, one dump of every goroutine (goroutinetest.Traces), of the
// goroutine whose id is id (goroutinetest.ID), or "" once it has returned.
func traceOf(traces []string, id uint64) string {
	header := fmt.Sprintf("goroutine %d [", id)
	for _, trace := range traces {
		if strings.HasPrefix(trace, header) {
			return trace
		}
	}
	return ""
}
