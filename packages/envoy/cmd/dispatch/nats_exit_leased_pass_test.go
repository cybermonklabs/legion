package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// deliveryReconcileLeaseName is the lease the delivery reconcile's pass runs under
// (delivery.deliveryReconcileLease), and the CI repair step with it.
const deliveryReconcileLeaseName = "delivery-reconcile"

// A leased pass holds its lease's database connection for the whole pass (duty.Exclusive), and the
// delivery reconcile's pass runs the CI repair step (delivery.Reconcile.WithCIRepair), whose first
// NATS read for a recorded loss range is the notification stream's info on the publisher's own
// connection (cievents.RepairStep.Run), a request that waits for nats.go's connection lock. A pass
// that starts while a socket write of the publisher takes no byte waits behind that write with the
// lease connection held, and the pool's close at shutdown (closePool) waits for every connection in
// use for as long as the database answers. The shutdown must still end by its exit deadline, so the
// two NATS closes fit inside stopGrace: the step reads on the pass's context, which the signal
// ends. Mutant: the step's read on a context the signal does not end (the shutdown runs past its
// exit deadline; fails).
//
//nolint:paralleltest // it holds the shutdown to its exit deadline, a wall-clock bound load could break.
func TestDispatchShutdownEndsByTheExitDeadlineWhileALeasedPassWaitsOnTheStalledPublisher(t *testing.T) {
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
	step := cievents.NewRepairStep(database.Pool, &lanerepair.Publisher{Bus: publisher}, slog.Default())
	// Record a lost prefix so the repair pass reaches the publisher rather than returning idle.
	stream, err := publisher.NotificationStreamInfo(t.Context())
	if err != nil || stream.Epoch == 0 || stream.Now.IsZero() {
		t.Fatalf("read the notification stream for the loss fixture: %+v (%v)", stream, err)
	}
	stream.FirstSeq, stream.LastSeq = 3, 3
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		_, err := cievents.CaptureCILoss(t.Context(), tx, bus.DispatchCIDurable, stream.Epoch, 1, stream.Now.Add(-time.Minute), stream)
		return err
	}); err != nil {
		t.Fatalf("record the lost CI prefix: %v", err)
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
		duty.Exclusive(ctx, nil, deliveryReconcileLeases, deliveryReconcileLeaseName, time.Now(), time.Minute, func(ctx context.Context) {
			passes <- goroutinetest.ID()
			// What the delivery reconcile's pass runs before its settings gate (runCIRepair).
			step.Run(ctx, time.Now().Add(time.Minute))
		})
	}()
	pass := testwait.Receive(t, "the delivery reconcile pass to start under its lease", passes)
	// The stalled write keeps the repair pass's stream info request from being sent. Each reading
	// dumps every goroutine, so it is asked every 100 ms rather than at the package's pace.
	trace := testwait.UntilPolling(t, 100*time.Millisecond, "the repair step to wait in its stream info read behind the stalled publisher", func() (string, bool) {
		select {
		case <-passed:
			t.Fatal("the delivery reconcile pass returned with the publisher's write still stalled")
		default:
		}
		waiting := traceOf(goroutinetest.Traces(), pass)
		return waiting, strings.Contains(waiting, "bus.(*Client).NotificationStreamInfo")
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
		deadline, err := serveUntilStopped(ctx, signal, server, startServing(signal, server, listener), service, database.Pool,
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
