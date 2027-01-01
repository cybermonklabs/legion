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

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/lanerepair"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const deliveryReconcileLeaseName = "delivery-reconcile"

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
	step := cievents.NewRepairStep(database.Pool, &lanerepair.Publisher{Bus: publisher},
		cievents.DefaultWaits, slog.Default(), metrics.New())
	stream, err := publisher.NotificationStreamInfo(t.Context())
	if err != nil || stream.Epoch == 0 || stream.Now.IsZero() {
		t.Fatalf("read the notification stream for the loss fixture: %+v (%v)", stream, err)
	}
	stream.FirstSeq, stream.LastSeq = 3, 3
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		_, err := cievents.CaptureCILoss(t.Context(), tx, envoybustest.DispatchCIDurable, stream.Epoch, 1, stream.Now.Add(-time.Minute), stream)
		return err
	}); err != nil {
		t.Fatalf("record the lost CI prefix: %v", err)
	}
	hold.HoldStalledWrite(t, publisher.Connection())
	if t.Failed() {
		return
	}

	ctx, signal := context.WithCancel(t.Context())
	defer signal()
	passes, passed := make(chan uint64, 1), make(chan struct{})
	go func() {
		defer close(passed)
		duty.Exclusive(ctx, nil, deliveryReconcileLeases, deliveryReconcileLeaseName, time.Now(), time.Minute, func(ctx context.Context) {
			passes <- goroutinetest.ID()
			step.Run(ctx, time.Now().Add(time.Minute))
		})
	}()
	pass := testwait.Receive(t, "the delivery reconcile pass to start under its lease", passes)
	trace := testwait.UntilPolling(t, 100*time.Millisecond, "the repair step to wait in its first read of NATS behind the stalled publisher", func() (string, bool) {
		select {
		case <-passed:
			t.Fatal("the delivery reconcile pass returned with the publisher's write still stalled")
		default:
		}
		waiting := traceOf(goroutinetest.Traces(), pass)
		return waiting, strings.Contains(waiting, "bus.(*Client).CIConsumerInfoOn")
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
		deadline, err := serveUntilStopped(ctx, signal, startServing(t.Context(), signal, server, listener), nil, func(time.Time) {}, shutdownPlan{
			progress: stopProgressOn(t, clock.Real()),
			server:   server, documents: service, pool: database.Pool, stopAdmission: func() {},
			running: noneRunning, deregister: func() {}, httpDrain: httpDrainBeforeDocuments, probes: shutdownProbes(0),
		})
		returned <- stopped{deadline, err, time.Now()}
	}()
	shutdown := testwait.Receive(t, "the shutdown to start", ids)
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

func traceOf(traces []string, id uint64) string {
	header := fmt.Sprintf("goroutine %d [", id)
	for _, trace := range traces {
		if strings.HasPrefix(trace, header) {
			return trace
		}
	}
	return ""
}
