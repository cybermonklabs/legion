package bus_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

//nolint:paralleltest // It changes NATS_NKEY_SEED.
func TestCoreAnswersWaitForBothRefusalsAfterAReconnect(t *testing.T) {
	seed, public := testnats.User(t)
	const first, second = "roles.send", "roles.read"
	server, uri := testnats.StartConfig(t, testnats.SubscribeGrantConfig(public, first, second, "_INBOX.>"), []string{"-js"}, false)
	t.Setenv("NATS_NKEY_SEED", seed)
	client, err := bus.Connect([]string{uri}, bustest.Answered(t)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	for _, subject := range []string{first, second} {
		if _, err := client.SubscribeCore(subject, func(*nats.Msg) {}, "listeners"); err != nil {
			t.Fatal(err)
		}
	}
	held, free := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(free) })
	t.Cleanup(release)
	var once sync.Once
	client.AddDisconnectHook(func() { once.Do(func() { close(held); <-free }) })
	server.Restart(t, testnats.SubscribeGrantConfig(public, "_INBOX.>"))
	testwait.Receive(t, "the callback dispatcher to wait", held)
	waitFor(t, "NATS to reconnect behind the callback", func() bool {
		return client.Connection().Status() == nats.CONNECTED && client.Connection().Stats().Reconnects > 0
	})
	answered := make(chan error, 1)
	go func() { answered <- client.CoreRefusal(testnats.Context(t), client.Connection(), first) }()
	canceled, cancel := context.WithCancel(testnats.Context(t))
	defer cancel()
	canceledAnswer := make(chan error, 1)
	go func() { canceledAnswer <- client.CoreRefusal(canceled, client.Connection(), second) }()
	select {
	case err := <-answered:
		t.Fatalf("the core answer ran ahead of the refusal callbacks: %v", err)
	case err := <-canceledAnswer:
		t.Fatalf("the second core answer ran ahead of the refusal callbacks: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	cancel()
	if err := testwait.Receive(t, "the confirmation to stop before its callbacks run", canceledAnswer); !errors.Is(err, context.Canceled) {
		t.Fatalf("the canceled confirmation returned %v, want context.Canceled", err)
	}
	release()
	if err := testwait.Receive(t, "both refusals to be recorded", answered); err == nil {
		t.Fatal("the refused first subject was answered as accepted")
	}
	if client.CoreSubOK(first) || client.CoreSubOK(second) {
		t.Fatal("one of the refused subscriptions still stands")
	}
	if err := client.CoreRefusal(testnats.Context(t), client.Connection(), second); err == nil {
		t.Fatal("the refused second subject was answered as accepted")
	}
}

func TestCoreConfirmationNeedsALiveConnection(t *testing.T) {
	t.Parallel()
	client := &bus.Client{}
	if err := client.CoreRefusal(t.Context(), nil, "roles.read"); !errors.Is(err, nats.ErrConnectionClosed) {
		t.Fatalf("a missing connection returned %v, want nats.ErrConnectionClosed", err)
	}
}
