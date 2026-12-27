//go:build natslive

package catchup

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestEndpointRegistrationAfterStopTookNoServiceInstallsNoSubscriptionsBeforeDrainEnds(t *testing.T) {
	t.Parallel()
	s, admin := newServingLockService(t)
	handlerEntered, releaseHandler := make(chan struct{}), make(chan struct{})
	freeHandler := sync.OnceFunc(func() { close(releaseHandler) })
	t.Cleanup(freeHandler)
	if !s.goTracked(func() {
		close(handlerEntered)
		<-releaseHandler
	}) {
		t.Fatal("the live replica refused work before Stop")
	}
	testwait.Receive(t, "the admitted handler to reach its drain hold", handlerEntered)
	registrationEntered, releaseRegistration := make(chan struct{}), make(chan struct{})
	freeRegistration := sync.OnceFunc(func() { close(releaseRegistration) })
	t.Cleanup(freeRegistration)
	s.hooks.endpointsFlush = func(ctx context.Context, _ func(context.Context) error) error {
		close(registrationEntered)
		<-releaseRegistration
		return ctx.Err()
	}

	ctx := testwait.Context(t)
	ids, stopped := make(chan uint64, 1), make(chan error, 1)
	stopDone := make(chan struct{})
	go func() {
		defer close(stopDone)
		ids <- goroutinetest.ID()
		stopped <- s.Stop(ctx)
	}()
	t.Cleanup(func() {
		freeHandler()
		testwait.ReceiveInCleanup(t, "the replica's stop", stopDone)
	})
	id := testwait.Receive(t, "Stop to start", ids)
	created := fmt.Sprintf("created by github.com/sjawhar/envoy/internal/catchup.(*Service).Stop in goroutine %d", id)
	testwait.UntilBeforeAnswer(t, "Stop to take its service and wait for admitted handlers", "Stop", stopped, func() (string, bool) {
		for _, trace := range goroutinetest.Traces() {
			if strings.Contains(trace, created) && strings.Contains(trace, "sync.(*WaitGroup).Wait(") {
				return trace, true
			}
		}
		return "Stop has not reached its admitted-handler wait", false
	})
	s.mu.Lock()
	stopping, service := s.stopping, s.service
	s.mu.Unlock()
	if !stopping || service != nil {
		t.Fatalf("the held Stop has stopping=%t and service=%p, want stopping with no endpoint service", stopping, service)
	}

	registered := make(chan struct{})
	go func() {
		defer close(registered)
		s.setServing(servingSendConn, true, "")
	}()
	t.Cleanup(func() {
		freeRegistration()
		testwait.ReceiveInCleanup(t, "the registration that began after Stop", registered)
	})
	select {
	case <-registrationEntered:
	case <-registered:
	case <-ctx.Done():
		t.Fatal("the registration neither ended nor reached its final subscription flush")
	}
	if err := s.answer.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	installed := s.service
	s.mu.Unlock()
	if installed != nil {
		t.Error("registration after Stop took a nil service installed an endpoint service before the drain ended")
	}
	var subscriptions []string
	for _, e := range s.endpoints() {
		subject := strings.ReplaceAll(e.subject, "*", "stopped")
		subscriptions = append(subscriptions, testnats.Subscriptions(t, admin, subject)...)
	}
	subscriptions = append(subscriptions, testnats.Subscriptions(t, admin, "$SRV.PING."+ServiceName)...)
	if len(subscriptions) != 0 {
		t.Errorf("registration after Stop took a nil service left endpoint or discovery subscriptions before the drain ended: %v", subscriptions)
	}
	if !s.answer.Connected() {
		t.Error("the endpoint subscriptions disappeared only because the answering connection closed")
	}
	select {
	case err := <-stopped:
		t.Fatalf("Stop ended before its admitted handler was released: %v", err)
	default:
	}
	freeRegistration()
	testwait.Receive(t, "the registration that began after Stop to end", registered)
	freeHandler()
	if err := testwait.Receive(t, "Stop after the admitted handler drained", stopped); err != nil {
		t.Fatal(err)
	}
}

func TestStopDuringFirstStartupEndpointFlushSubscribesNoLaterEndpointsBeforeDrainEnds(t *testing.T) {
	t.Parallel()
	server, uri := testnats.StartConfig(t, "", []string{"-js", "-V"}, true)
	s := newFormGateService(t, uri, slog.New(slog.NewTextHandler(io.Discard, nil)))
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	proxy := testnats.StartProxy(t, uri)
	answer, err := bus.Connect([]string{proxy.URL()},
		bus.WithEnvironment(func(string) (string, bool) { return "", false }),
		bus.WithoutReconnect(), bus.WithoutStreamSubjects(),
		bus.WithStoreGate(s.holdStores, s.storePermission))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(answer.Close)
	s.answer = answer
	s.started = true
	s.gate.notHolding = [servingCauses]bool{servingSendConn: true}
	s.workMu.Lock()
	t.Cleanup(func() {
		if !s.stopped() {
			close(s.stop)
		}
		s.workMu.Unlock()
		s.handlers.Wait()
		s.stopEndpoints()
	})

	handlerEntered, releaseHandler := make(chan struct{}), make(chan struct{})
	freeHandler := sync.OnceFunc(func() { close(releaseHandler) })
	t.Cleanup(freeHandler)
	if !s.goTracked(func() {
		close(handlerEntered)
		<-releaseHandler
	}) {
		t.Fatal("the live replica refused work before Stop")
	}
	testwait.Receive(t, "the admitted handler to reach its drain hold", handlerEntered)

	proxy.FreezeServerReplies()
	ids, registered := make(chan uint64, 1), make(chan struct{}, 1)
	registrationDone := make(chan struct{})
	go func() {
		defer close(registrationDone)
		defer close(s.startDone)
		ids <- goroutinetest.ID()
		s.setServing(servingSendConn, true, "")
		registered <- struct{}{}
	}()
	t.Cleanup(func() {
		if !s.stopped() {
			close(s.stop)
		}
		proxy.Restore()
		testwait.ReceiveInCleanup(t, "the startup endpoint registration", registrationDone)
	})
	id := testwait.Receive(t, "the startup endpoint registration to start", ids)
	header := fmt.Sprintf("goroutine %d [select", id)
	testwait.UntilBeforeAnswer(t, "the first endpoint's unanswered subscription flush", "registration", registered, func() (string, bool) {
		trace, _ := goroutinetest.Trace(id)
		return trace, strings.HasPrefix(trace, header) &&
			strings.Contains(trace, ".(*Service).AddEndpoint(") &&
			strings.Contains(trace, ".(*Conn).FlushWithContext(")
	})
	const firstSubject = "envoy.catchup.v1.tail.session.stopping.stopping"
	testwait.UntilBeforeAnswer(t, "the first endpoint's subscription to reach the server", "registration", registered, func() ([]string, bool) {
		subscriptions := testnats.Subscriptions(t, admin, firstSubject)
		return subscriptions, len(subscriptions) == 1
	})
	served := s.endpoints()
	const firstTrace = " - <<- [SUB envoy.catchup.v1.tail.session.*.* "
	if trace := server.Log(); !strings.Contains(trace, firstTrace) {
		t.Fatalf("the server did not record the first endpoint's SUB: %s", trace)
	}
	for _, e := range served[1:] {
		subject := strings.ReplaceAll(e.subject, "*", "stopping")
		if subscriptions := testnats.Subscriptions(t, admin, subject); len(subscriptions) != 0 {
			t.Fatalf("a later endpoint subscribed before the first endpoint's flush was released: %v", subscriptions)
		}
	}

	ctx := testwait.Context(t)
	stopIDs, stopped := make(chan uint64, 1), make(chan error, 1)
	stopDone := make(chan struct{})
	go func() {
		defer close(stopDone)
		stopIDs <- goroutinetest.ID()
		stopped <- s.Stop(ctx)
	}()
	t.Cleanup(func() {
		proxy.Restore()
		freeHandler()
		testwait.ReceiveInCleanup(t, "the replica's stop", stopDone)
	})
	stopID := testwait.Receive(t, "Stop to start", stopIDs)
	testwait.UntilBeforeAnswer(t, "Stop to mark the replica stopping during startup registration", "Stop", stopped, func() (bool, bool) {
		s.mu.Lock()
		stopping := s.stopping
		s.mu.Unlock()
		return stopping, stopping
	})
	select {
	case <-registered:
		t.Fatal("startup registration ended before its first endpoint flush was released")
	default:
	}
	proxy.Restore()
	testwait.Receive(t, "the startup endpoint registration to end", registered)
	created := fmt.Sprintf("created by github.com/sjawhar/envoy/internal/catchup.(*Service).Stop in goroutine %d", stopID)
	testwait.UntilBeforeAnswer(t, "Stop to wait for admitted handlers after startup registration", "Stop", stopped, func() (string, bool) {
		for _, trace := range goroutinetest.Traces() {
			if strings.Contains(trace, created) && strings.Contains(trace, "sync.(*WaitGroup).Wait(") {
				return trace, true
			}
		}
		return "Stop has not reached its admitted-handler wait", false
	})
	if err := answer.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	trace := server.Log()
	for _, e := range served[1:] {
		if strings.Contains(trace, " - <<- [SUB "+e.subject+" ") {
			t.Errorf("startup registration subscribed the later endpoint %s after Stop began", e.subject)
		}
	}
	s.mu.Lock()
	installed := s.service
	s.mu.Unlock()
	if installed != nil {
		t.Error("Stop left the endpoint service installed after startup registration ended")
	}
	var subscriptions []string
	for _, e := range served {
		subject := strings.ReplaceAll(e.subject, "*", "stopping")
		subscriptions = append(subscriptions, testnats.Subscriptions(t, admin, subject)...)
	}
	subscriptions = append(subscriptions, testnats.Subscriptions(t, admin, "$SRV.PING."+ServiceName)...)
	if len(subscriptions) != 0 {
		t.Errorf("Stop left endpoint or discovery subscriptions before the drain ended: %v", subscriptions)
	}
	if !answer.Connected() {
		t.Error("the endpoint subscriptions disappeared only because the answering connection closed")
	}
	select {
	case err := <-stopped:
		t.Fatalf("Stop ended before its admitted handler was released: %v", err)
	default:
	}
	freeHandler()
	if err := testwait.Receive(t, "Stop after the admitted handler drained", stopped); err != nil {
		t.Fatal(err)
	}
}
