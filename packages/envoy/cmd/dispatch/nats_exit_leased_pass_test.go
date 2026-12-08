package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A leased pass holds its lease's database connection for the whole pass (duty.Exclusive), and the
// CI reconcile pass first binds its CI record writer on the publisher's own connection
// (ciReconciler's open, cistore.OpenWriter), a KV bind that waits for nats.go's connection lock. A
// pass that starts while a socket write of the publisher takes no byte waits behind that write with
// the lease connection held, and the pool's close at shutdown (closePool) waits for every
// connection in use for as long as the database answers. The shutdown must still end by its exit
// deadline, so the two NATS closes fit inside stopGrace.
func TestDispatchShutdownEndsByTheExitDeadlineWhileALeasedPassWaitsOnTheStalledPublisher(t *testing.T) {
	// Not parallel: it holds the shutdown to its exit deadline, a wall-clock bound load could break.
	testnats.RequireSocketQueues(t)
	database := storetest.Open(t)
	_, url := testnats.Start(t)
	makeCIStateBucket(t, url)
	hold := testnats.StartHandshakeHold(t, url)
	start := connectDispatchStream(t, []string{hold.URL()}, nil)
	start.awaitReconciled(t)
	publisher := start.client
	leaseCallers, err := database.Pool.Leases()
	if err != nil {
		t.Fatalf("open the lease pool: %v", err)
	}
	ciReconcileLeases, err := leaseCallers.For("CI reconcile")
	if err != nil {
		t.Fatalf("reserve the CI reconcile pass's lease connection: %v", err)
	}
	hold.HoldStalledWrite(t, publisher.Connection())
	if t.Failed() {
		return
	}

	// The signal's context: main runs its leased loops and its serving on one.
	ctx, signal := context.WithCancel(t.Context())
	defer signal()
	logger := logging.New("ci-reconcile")
	passes, passed := make(chan uint64, 1), make(chan struct{})
	go func() {
		defer close(passed)
		duty.Exclusive(ctx, nil, ciReconcileLeases, cireconcile.Lease, time.Now(), time.Minute, func(context.Context) {
			passes <- goroutinetest.ID()
			// What ciReconciler's open does at the start of every pass.
			_, _ = cistore.OpenWriter(publisher.Connection(), publisher.JS(), logger, cistore.NewVerifyWatch(logger))
		})
	}()
	pass := testwait.Receive(t, "the CI reconcile pass to start under its lease", passes)
	// Read this pass's own stack: only its call of OpenWriter parked in the bind's refusal read
	// shows that the bind is still in flight. OpenWriter's bind (bus.OpenKeyValue under
	// context.Background, which bus.Bounded runs on the caller's goroutine) sends its request on a
	// goroutine of its own (bus.refusedByRecord) and waits on this one, with no bound of its own,
	// for the answer. RequireLockHeld below then shows that the stalled write holds the connection
	// lock that send needs, so the pass waits behind that write and does not merely start slowly.
	// Each reading dumps every goroutine, so it is asked every 100 ms rather than at the package's
	// pace.
	trace := testwait.UntilPolling(t, 100*time.Millisecond, "the CI reconcile pass to wait in its bind behind the stalled publisher", func() (string, bool) {
		select {
		case <-passed:
			t.Fatal("the CI reconcile pass returned with the publisher's write still stalled")
		default:
		}
		trace := traceOf(pass)
		return trace, strings.Contains(trace, "internal/cistore.OpenWriter") &&
			strings.Contains(trace, "internal/bus.refusedByRecord")
	})
	testnats.RequireLockHeld(t, publisher.Connection())
	if held, err := duty.LeaseHeld(t.Context(), database.Pool, cireconcile.Lease); err != nil || !held {
		t.Fatalf("the CI reconcile pass's lease held = %t, %v; want it held while the pass runs", held, err)
	}
	t.Logf("the CI reconcile pass waits behind the stalled write under its lease:\n%s", trace)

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
	ids, returned := make(chan uint64, 1), make(chan stopped, 1)
	signal()
	go func() {
		ids <- goroutinetest.ID()
		deadline, err := serveUntilStopped(ctx, signal, server, listener, service, database.Pool,
			func(time.Time) {}, func() {}, func() {}, func() {}, nil, nil, httpDrainBeforeDocuments, shutdownProbes(0))
		returned <- stopped{deadline, err, time.Now()}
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
		t.Fatalf("the shutdown had not returned after the signal with a CI reconcile pass waiting on the stalled publisher under its lease: "+
			"the NATS closes then run past stopGrace (%s), when the runtime kills Dispatch. The shutdown waits in:\n%s", stopGrace, traceOf(shutdown))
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
