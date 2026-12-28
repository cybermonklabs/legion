package main

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestCapturedPublisherCloseJoinsItsConnectionsTransportTails(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	publisher := connectDispatchPublisher(t, url, url)
	hold := make(chan struct{})
	releaseTail := sync.OnceFunc(func() { close(hold) })
	t.Cleanup(releaseTail)
	if !bus.GoOnConnection(context.Background(), publisher.Connection(), func(context.Context) { <-hold }) {
		t.Fatal("the publisher's connection refused a transport tail before capture")
	}
	exit := &publisherExit{clk: clock.Real(), client: publisher}
	ids, finished := make(chan uint64, 1), make(chan struct{})
	go func() {
		defer close(finished)
		ids <- goroutinetest.ID()
		exit.closeCaptured()
	}()
	t.Cleanup(func() {
		releaseTail()
		testwait.ReceiveInCleanup(t, "the captured publisher Close at cleanup", finished)
	})
	closer := testwait.Receive(t, "the captured publisher Close to start", ids)
	testwait.Until(t, "the captured publisher Close to wait for its connection's transport tail", func() (string, bool) {
		select {
		case <-finished:
			t.Fatal("the captured publisher Close returned while a transport tail of its connection was still running")
		default:
		}
		trace, live := goroutinetest.Trace(closer)
		header, _, _ := strings.Cut(trace, "\n")
		parked := !strings.Contains(header, "[running") && !strings.Contains(header, "[runnable")
		return trace, live && parked && strings.Contains(trace, ".(*transportTails).join(")
	})
	if !publisher.Connection().IsClosed() {
		t.Fatal("the captured publisher Close joined its tails before the actual Close returned")
	}
	releaseTail()
	testwait.Receive(t, "the captured publisher Close after its transport tail returned", finished)
}
