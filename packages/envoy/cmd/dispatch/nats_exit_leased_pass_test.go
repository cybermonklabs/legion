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
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// passOutlastsItsBound is how long a CI reconcile pass must run on with the publisher's write
// stalled to be waiting for the connection lock: longer than its KV bind's own request bound.
const passOutlastsItsBound = bus.RequestTimeout + 5*time.Second

// A leased pass holds its lease's database connection for the whole pass (duty.Exclusive), and the
// CI reconcile pass first binds its CI record writer on the publisher's own connection
// (ciReconciler's open, cistore.OpenWriter), a KV bind that waits for nats.go's connection lock. A
// pass that starts while a socket write of the publisher takes no byte waits behind that write with
// the lease connection held, and the pool's close at shutdown (closePool) waits for every
// connection in use for as long as the database answers. The shutdown must still end by its exit
// deadline, so the two NATS closes fit inside stopGrace (dispatch://LINUX-2554/spec#b-r-exit-bounded).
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
	// A bind that lacks only its answer gives up within the KV request's bound (bus.RequestTimeout),
	// so a pass still running past passOutlastsItsBound waits for the lock the stalled write holds.
	select {
	case <-passed:
		t.Fatal("the CI reconcile pass returned with the publisher's write still stalled")
	case <-time.After(passOutlastsItsBound):
	}
	testnats.RequireLockHeld(t, publisher.Connection())
	if !leaseHeld(t, database, cireconcile.Lease) {
		t.Fatal("the CI reconcile pass runs with its lease not held")
	}
	t.Logf("the CI reconcile pass waits behind the stalled write under its lease:\n%s", traceOf(pass))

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
			func(time.Time) {}, func() {}, func() {}, func() {}, nil, nil, httpDrainBeforeDocuments)
		returned <- stopped{deadline, err, time.Now()}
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
		t.Fatalf("the shutdown had not returned %s after the signal with a CI reconcile pass waiting on the stalled publisher under its lease: "+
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

// leaseHeld reports whether a session of this test's database holds the duty lease name
// (duty.Exclusive's pg_try_advisory_lock on the lease namespace and hashtext(name)).
func leaseHeld(t *testing.T, database *store.Store, name string) bool {
	t.Helper()
	var held bool
	if err := database.Pool.QueryRow(context.Background(), `
		select exists (
			select 1 from pg_locks
			where locktype = 'advisory' and granted and objsubid = 2
			  and database = (select oid from pg_database where datname = current_database())
			  and objid = ((hashtext($1)::bigint + 4294967296) % 4294967296)::oid
		)`, name).Scan(&held); err != nil {
		t.Fatalf("read whether the %s lease is held: %v", name, err)
	}
	return held
}
