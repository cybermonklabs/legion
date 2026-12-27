//go:build natslive

package catchup

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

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
