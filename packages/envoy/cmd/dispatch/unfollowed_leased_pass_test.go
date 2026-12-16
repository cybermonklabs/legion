package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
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

// unfollowedReplacement closes publisher's connection under it, as nats.go closes a connection
// whose reconnects ran out, and waits until the publisher has dialled and installed its
// replacement and has run its reconnect hooks on it, then returns that replacement. A connection is
// followed one at a time (the bus's lifeOf): the deployed subjects' read at the publisher's first
// connection followed that connection, and that hook reads the subjects no more once a read has
// succeeded (readDeployedSubjectsUntilRead), so no hook sends a watched request on the replacement.
// The row reads that nothing follows it (bus.UnfollowedForTest) before it relies on it.
func unfollowedReplacement(t *testing.T, publisher *bus.Client) *natsgo.Conn {
	t.Helper()
	closed := publisher.Connection()
	hooked := publisher.HookedConnectionEvents()
	closed.Close()
	testwait.Until(t, "Dispatch's publisher to replace its closed connection and run its reconnect hooks on the replacement", func() (string, bool) {
		replaced := publisher.Connection() != closed
		stall, err := publisher.HookStall()
		if replaced && publisher.Connected() && publisher.HookedConnectionEvents() > hooked && stall == 0 {
			return "", true
		}
		return fmt.Sprintf("replaced %t, connected %t, hooked events %d (before the close %d), hook stall %s, last hook error %v",
			replaced, publisher.Connected(), publisher.HookedConnectionEvents(), hooked, stall, err), false
	})
	return publisher.Connection()
}

// R4-2, C4 on a connection nothing follows: TestDispatchShutdownEndsByTheExitDeadlineWhileALeasedPassWaitsOnTheStalledPublisher
// with the CI reconcile pass's bind as the first follow of the publisher's connection. The pass
// binds its CI record writer (cistore.OpenWriter, bus.OpenKeyValue under context.Background) on a
// connection the publisher has just installed in place of one that closed, which nothing follows
// yet, while a socket write of the publisher that takes no byte holds nats.go's connection lock.
// Following a connection registers nats.go's status listener, which waits for that lock. The bind
// must still be in flight past its watch's start: the pass waits in bus.boundedBeside, with no bound
// of its own, while the bind's refusal read (bus.refusedByRecord) runs in the goroutine
// bus.startBounded started from the pass, and its request waits behind the write. Nothing follows
// the connection before the pass, nor while it waits: the bind's own follow waits beside its call.
// The shutdown that comes then must end by its exit deadline with the pass's lease connection
// still held, as the followed connection's row requires.
//
// It passes on main, and the inline first-follow mutant fails it. There the pass follows the
// connection (bus.lifeOf) on its own goroutine before the bind's boundedBeside, and that follow
// waits for the stalled write until nats.go's write deadline (FlusherTimeout, a minute) fails the
// write and lets the lock go. The row then fails at the first of: the pass returning before its
// bind was seen in boundedBeside, the bind reaching boundedBeside with the connection already
// followed, or the wait for the bind in boundedBeside giving up with the pass's trace in that follow.
func TestDispatchShutdownEndsByTheExitDeadlineWhileTheFirstFollowOfThePublishersConnectionWaitsOnTheStalledWrite(t *testing.T) {
	// Not parallel: it holds the shutdown to its exit deadline, a wall-clock bound load could break.
	testnats.RequireSocketQueues(t)
	database := storetest.Open(t)
	_, url := testnats.Start(t)
	makeCIStateBucket(t, url)
	hold := testnats.StartHandshakeHold(t, url)
	// The periodic read of the deployed subjects is an hour away: it is a watched request, which
	// would follow the replacement before the pass does.
	publisher := connectDispatchPublisher(t, url, hold.URL(), bus.WithStreamSubjectsRefresh(time.Hour))
	conn := unfollowedReplacement(t, publisher)
	if !bus.UnfollowedForTest(conn) {
		t.Fatal("Dispatch's publisher's replacement connection is followed before the pass: the row needs a connection nothing follows, so that the pass's bind is its first follow")
	}
	leaseCallers, err := database.Pool.Leases()
	if err != nil {
		t.Fatalf("open the lease pool: %v", err)
	}
	ciReconcileLeases, err := leaseCallers.For("CI reconcile")
	if err != nil {
		t.Fatalf("reserve the CI reconcile pass's lease connection: %v", err)
	}
	hold.HoldStalledWrite(t, conn)
	if t.Failed() {
		return
	}
	if publisher.Connection() != conn || !bus.UnfollowedForTest(conn) {
		t.Fatal("Dispatch's publisher's connection changed or became followed before the write stalled: the row needs the pass's bind to be the first follow of the connection whose write stalls")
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
	// Read where this pass waits, as the followed connection's row reads it: its call of
	// OpenWriter parked in the bind's wait (bus.boundedBeside), while the bind's own refusal read
	// (bus.refusedByRecord, through bus.refusalReads.KeyValue), in the goroutine bus.startBounded
	// started from this pass, waits for its request. Each reading dumps every goroutine, so it is
	// asked every 100 ms rather than at the package's pace.
	started := fmt.Sprintf("internal/bus.startBounded[...] in goroutine %d\n", pass)
	trace := testwait.UntilPolling(t, 100*time.Millisecond, "the CI reconcile pass's bind, the first follow of a connection nothing follows, to wait in bus.boundedBeside with its refusal read in bus.startBounded's goroutine, behind the stalled publisher", func() (string, bool) {
		select {
		case <-passed:
			t.Fatal("the CI reconcile pass returned before its bind was seen waiting in bus.boundedBeside behind the stalled publisher: the bind's call did not start while the write stalled")
		default:
		}
		traces := goroutinetest.Traces()
		waiting := traceOf(traces, pass)
		if !strings.Contains(waiting, "internal/cistore.OpenWriter") || !strings.Contains(waiting, "internal/bus.boundedBeside") {
			return waiting, false
		}
		for _, call := range traces {
			if strings.Contains(call, started) && strings.Contains(call, "internal/bus.refusalReads.KeyValue") &&
				strings.Contains(call, "internal/bus.refusedByRecord") {
				return waiting + "\n\n" + call, true
			}
		}
		return waiting, false
	})
	// Read after the bind was seen in boundedBeside: a follow made before the call is in place by
	// then, and one made beside it still waits behind the write.
	if !bus.UnfollowedForTest(conn) {
		t.Fatalf("the publisher's connection was already followed once the pass's bind waited in bus.boundedBeside: the bind followed it before its call, and the call waited for that follow behind the stalled write:\n%s", trace)
	}
	testnats.RequireLockHeld(t, conn)
	if held, err := duty.LeaseHeld(t.Context(), database.Pool, cireconcile.Lease); err != nil || !held {
		t.Fatalf("the CI reconcile pass's lease held = %t, %v; want it held while the pass runs", held, err)
	}
	t.Logf("the CI reconcile pass waits behind the stalled write under its lease, on a connection nothing follows:\n%s", trace)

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
			"the NATS closes then run past stopGrace (%s), when the runtime kills Dispatch. The shutdown waits in:\n%s", stopGrace, traceOf(goroutinetest.Traces(), shutdown))
	}
}
