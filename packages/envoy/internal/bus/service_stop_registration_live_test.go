//go:build natslive

package bus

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

func TestAServiceStoppedDuringAnEndpointFlushRefusesLaterSubscriptionsBeforeDrainEnds(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	proxy := testnats.StartProxy(t, uri)
	client := serverClient(t, proxy.URL(), WithoutReconnect(), WithoutStreamSubjects())
	service := addService(t, client, ServiceConfig{Name: "stop-registration", Version: "1.0.0"})
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	entered := make(chan context.Context, 1)
	release, returned := make(chan struct{}), make(chan struct{})
	free := sync.OnceFunc(func() { close(release) })
	t.Cleanup(free)
	if err := service.AddEndpoint("held-handler", "svc.stop.held", func(ctx context.Context, _ *ServiceRequest) {
		entered <- ctx
		<-release
		close(returned)
	}); err != nil {
		t.Fatal(err)
	}
	if err := admin.Publish("svc.stop.held", nil); err != nil {
		t.Fatal(err)
	}
	if err := admin.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	handlerCtx := testwait.Receive(t, "the endpoint's held handler", entered)
	t.Cleanup(func() {
		free()
		testwait.ReceiveInCleanup(t, "the held endpoint handler", returned)
	})

	proxy.FreezeServerReplies()
	t.Cleanup(proxy.Restore)
	ids, added := make(chan uint64, 1), make(chan error, 1)
	addDone := make(chan struct{})
	go func() {
		defer close(addDone)
		ids <- goroutinetest.ID()
		added <- service.AddEndpoint("held-flush", "svc.stop.flushing", func(context.Context, *ServiceRequest) {})
	}()
	t.Cleanup(func() {
		proxy.Restore()
		testwait.ReceiveInCleanup(t, "the held endpoint registration", addDone)
	})
	id := testwait.Receive(t, "the endpoint registration to start", ids)
	header := fmt.Sprintf("goroutine %d [select", id)
	testwait.UntilBeforeAnswer(t, "the endpoint's unanswered subscription flush", "AddEndpoint", added, func() (string, bool) {
		trace, _ := goroutinetest.Trace(id)
		return trace, strings.HasPrefix(trace, header) && strings.Contains(trace, ".(*Conn).FlushWithContext(")
	})
	testwait.UntilBeforeAnswer(t, "the held endpoint's subscription to reach the server", "AddEndpoint", added, func() ([]string, bool) {
		subscriptions := testnats.Subscriptions(t, admin, "svc.stop.flushing")
		return subscriptions, len(subscriptions) == 1
	})

	stopped := make(chan error, 1)
	go func() { stopped <- service.Stop() }()
	if err := testwait.Receive(t, "Stop to finish while the endpoint flush is unanswered", stopped); err != nil {
		t.Fatal(err)
	}
	if handlerCtx.Err() == nil {
		t.Fatal("Stop left the held handler's context live")
	}
	if err := testwait.Receive(t, "the stopped endpoint's flush to end without a server reply", added); err == nil {
		t.Error("the endpoint's unanswered flush succeeded after Stop")
	}
	proxy.Restore()
	if err := client.Flush(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	for _, subject := range []string{"svc.stop.held", "svc.stop.flushing"} {
		testnats.AwaitNoSubscription(t, admin, subject)
	}

	if err := service.AddEndpoint("after-stop", "svc.stop.late", func(context.Context, *ServiceRequest) {}); err == nil {
		t.Error("AddEndpoint accepted an endpoint after Stop")
	}
	if err := client.Flush(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	if subscriptions := testnats.Subscriptions(t, admin, "svc.stop.late"); len(subscriptions) != 0 {
		t.Errorf("AddEndpoint after Stop left endpoint subscriptions before the held handler drained: %v", subscriptions)
	}
	if !service.Connected() {
		t.Error("the endpoint subscriptions disappeared only because the service's connection closed")
	}
	select {
	case <-returned:
		t.Error("the held handler drained before endpoint subscription checks")
	default:
	}
	free()
	testwait.Receive(t, "the held endpoint handler to drain", returned)
}
