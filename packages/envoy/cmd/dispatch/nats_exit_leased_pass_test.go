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

// passOutlastsItsBound is how long a leased pass must run on with the publisher's write stalled
// to be waiting for the connection lock: longer than its KV bind's own request bound.
const passOutlastsItsBound = bus.RequestTimeout + 5*time.Second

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
	start := connectDispatchStream(t, []string{hold.URL()}, nil)
	start.awaitReconciled(t)
	publisher := start.client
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
	// A bind that lacks only its answer gives up within the KV request's bound (bus.RequestTimeout),
	// so a pass still running past passOutlastsItsBound waits for the lock the stalled write holds.
	select {
	case <-passed:
		t.Fatal("the leased pass returned with the publisher's write still stalled")
	case <-time.After(passOutlastsItsBound):
	}
	testnats.RequireLockHeld(t, publisher.Connection())
	if held, err := duty.LeaseHeld(t.Context(), database.Pool, leasedPassLease); err != nil || !held {
		t.Fatalf("the leased pass's lease held = %t, %v; want it held while the pass runs", held, err)
	}
	t.Logf("the leased pass waits behind the stalled write under its lease:\n%s", traceOf(pass))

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
			func(deadline time.Time) { armed <- deadline }, func() {}, func() {}, func() {}, afterDrainHooks{}, nil, nil, httpDrainBeforeDocuments, shutdownProbes(0))
		at := time.Now()
		returned <- stopped{<-armed, err, at}
	}()
	shutdown := testwait.Receive(t, "the shutdown to start", ids)
	bound := stopGrace - shutdownExitReserve + time.Second
	select {
	case got := <-returned:
		if got.err != nil {
			t.Fatalf("serve returned %v", got.err)
		}
		if late := got.at.Sub(got.deadline); late > time.Second {
			t.Fatalf("the shutdown returned %s after its exit deadline, leaving the NATS closes less than their reserve", late.Round(time.Millisecond))
		}
	case <-time.After(bound):
		t.Fatalf("the shutdown had not returned %s after the signal with a leased pass waiting on the stalled publisher under its lease: "+
			"the NATS closes then run past stopGrace (%s), when the runtime kills Dispatch. The shutdown waits in:\n%s", bound, stopGrace, traceOf(shutdown))
	}
}

// traceOf is the trace of the goroutine whose id is id (goroutinetest.ID), from one dump of every
// goroutine, or "" once it has returned.
func traceOf(id uint64) string {
	header := fmt.Sprintf("goroutine %d [", id)
	for _, trace := range goroutinetest.Traces() {
		if strings.HasPrefix(trace, header) {
			return trace
		}
	}
	return ""
}
