package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// deliveryReconcileLeaseName is the lease the delivery reconcile's pass runs under
// (delivery.deliveryReconcileLease), and the CI repair step with it.
const deliveryReconcileLeaseName = "delivery-reconcile"

// A leased pass holds its lease's database connection for the whole pass (duty.Exclusive), and the
// delivery reconcile's pass runs the CI repair step (delivery.Reconcile.WithCIRepair), whose first
// read of NATS is dispatch-ci's info on the publisher's own connection (cievents.RepairStep.Run's
// cutoff, lanerepair.Publisher.Pending), a request that waits for nats.go's connection lock. A pass
// that starts while a socket write of the publisher takes no byte waits behind that write with the
// lease connection held, and the pool's close at shutdown (closePool) waits for every connection in
// use for as long as the database answers. The shutdown must still end by its exit deadline, so the
// two NATS closes fit inside stopGrace: the step reads on the pass's context, which the signal
// ends. Mutant: the step's read on a context the signal does not end (the shutdown runs past its
// exit deadline; fails).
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
	deliveryReconcileLeases, err := leaseCallers.For("delivery reconcile")
	if err != nil {
		t.Fatalf("reserve the delivery reconcile pass's lease connection: %v", err)
	}
	step := cievents.NewRepairStep(database.Pool, &lanerepair.Publisher{Bus: publisher}, cievents.DefaultWaits, logging.New("ci-repair"), metrics.New())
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
		duty.Exclusive(ctx, nil, deliveryReconcileLeases, deliveryReconcileLeaseName, time.Now(), time.Minute, func(ctx context.Context) {
			passes <- goroutinetest.ID()
			// What the delivery reconcile's pass runs before its settings gate (runCIRepair).
			step.Run(ctx, time.Now().Add(time.Minute))
		})
	}()
	pass := testwait.Receive(t, "the delivery reconcile pass to start under its lease", passes)
	// Read where this pass waits: in the step's read of dispatch-ci's info, the request the stalled
	// write keeps from being sent. Each reading dumps every goroutine, so it is asked every 100 ms
	// rather than at the package's pace.
	trace := testwait.UntilPolling(t, 100*time.Millisecond, "the repair step to wait in its read of dispatch-ci behind the stalled publisher", func() (string, bool) {
		select {
		case <-passed:
			t.Fatal("the delivery reconcile pass returned with the publisher's write still stalled")
		default:
		}
		waiting := traceOf(goroutinetest.Traces(), pass)
		return waiting, strings.Contains(waiting, "lanerepair.(*Publisher).Pending")
	})
	testnats.RequireLockHeld(t, publisher.Connection())
	if held, err := duty.LeaseHeld(t.Context(), database.Pool, deliveryReconcileLeaseName); err != nil || !held {
		t.Fatalf("the delivery reconcile pass's lease held = %t, %v; want it held while the pass runs", held, err)
	}
	t.Logf("the repair step waits behind the stalled write under the delivery reconcile's lease:\n%s", trace)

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
		t.Fatalf("the shutdown had not returned after the signal with a delivery reconcile pass waiting on the stalled publisher under its lease: "+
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
