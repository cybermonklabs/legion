package bus

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/nats-io/nats.go"
)

func TestDrainLetsTheDeliveriesOfABindEndingAfterTheStopFinish(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		late bool
	}{
		{name: "before Drain takes the subscriptions"},
		{name: "after Drain has taken its last", late: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			uri := testnats.URL(t)
			client, err := ConnectOwningStream([]string{uri})
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			defer client.Close()
			if _, err := client.SubscribeCore("notifications.role.already-bound", func(*nats.Msg) {}); err != nil {
				t.Fatalf("subscribe the first core subject: %v", err)
			}
			holderSubject := contracts.LegacyAgentSubject("drain-late-bind-holder")

			release := make(chan struct{})
			releaseHandlers := sync.OnceFunc(func() { close(release) })
			defer releaseHandlers()
			started := make(chan struct{}, 2)
			var finished, forwarded atomic.Int32
			var forwardErr atomic.Value
			handler := func(*nats.Msg) {
				defer finished.Add(1)
				started <- struct{}{}
				<-release
				if tc.late {
					return
				}
				forward, err := client.StartRequestStoredTo(holderSubject, contracts.Envelope{EventID: "drain-late-bind"}, ForwardMsgID("drain-late-bind", holderSubject), 2*time.Second, Keep{})
				if err == nil {
					_, err = forward.Wait()
				}
				if err != nil {
					forwardErr.Store(err.Error())
					return
				}
				forwarded.Add(1)
			}

			const roleSubject = "notifications.role.drain-late-bind"
			client.subscriptionsMu.Lock()
			slot := &recoverableSubscription{transport: coreSubscription, subject: roleSubject, queue: "drain-late-bind", handler: handler, binding: make(chan struct{})}
			client.coreSubscriptions[roleSubject] = slot
			registration := *slot
			client.subscriptionsMu.Unlock()
			sub, err := bind(registration, client.Conn, client.js)
			if err != nil {
				t.Fatalf("bind: %v", err)
			}
			if err := client.Conn.FlushWithContext(testnats.Context(t)); err != nil {
				t.Fatalf("flush the bind: %v", err)
			}
			publisher := testnats.Connect(t, uri)
			defer publisher.Close()
			for range 2 {
				if err := publisher.Publish(roleSubject, []byte(`{}`)); err != nil {
					t.Fatalf("publish: %v", err)
				}
			}
			if err := publisher.FlushWithContext(testnats.Context(t)); err != nil {
				t.Fatalf("flush the publishes: %v", err)
			}
			testwait.Receive(t, "the first role message to reach the handler", started)
			testwait.Until(t, "the second role message to queue behind the first (the last read is how many were pending)", func() (int, bool) {
				pending, _, _ := sub.Pending()
				return pending, pending == 2
			})
			client.subscriptionsMu.Lock()
			client.stopMode = clientDraining
			if tc.late {
				client.stopMode = clientDrainCollected
			}
			client.subscriptionsMu.Unlock()
			client.stop()
			_ = client.endBind(slot, sub, nil, true)
			drained := make(chan error, 1)
			go func() { drained <- client.Drain(5 * time.Second) }()
			time.Sleep(200 * time.Millisecond)
			releaseHandlers()
			if err := testwait.Receive(t, "Drain to return", drained); err != nil {
				t.Fatalf("drain: %v", err)
			}
			if finished := finished.Load(); finished != 2 {
				t.Fatalf("%d of the 2 role messages routed to the bind finished in the handler before Drain returned; want both", finished)
			}
			if forwarded := forwarded.Load(); !tc.late && forwarded != 2 {
				t.Fatalf("%d of the 2 role messages routed to the bind were forwarded (last forward error: %v); want both", forwarded, forwardErr.Load())
			}
		})
	}
}

func TestCloseDoesNotInstallABindThatFinishesAfterStop(t *testing.T) {
	t.Parallel()
	client, err := ConnectOwningStream([]string{testnats.URL(t)})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)

	const subject = "notifications.role.close-after-bind"
	client.subscriptionsMu.Lock()
	slot := &recoverableSubscription{
		transport: coreSubscription,
		subject:   subject,
		handler:   func(*nats.Msg) {},
		binding:   make(chan struct{}),
	}
	client.coreSubscriptions = map[string]*recoverableSubscription{subject: slot}
	registration := *slot
	client.subscriptionsMu.Unlock()
	sub, err := bind(registration, client.Conn, client.js)
	if err != nil {
		t.Fatalf("bind: %v", err)
	}

	client.Close()
	if err := client.endBind(slot, sub, nil, true); !errors.Is(err, errStopped) {
		t.Fatalf("end bind after Close: %v, want %v", err, errStopped)
	}
	client.subscriptionsMu.Lock()
	active := slot.active
	client.subscriptionsMu.Unlock()
	if active != nil {
		t.Fatal("a bind that finished after Close was installed as active")
	}
}

func TestStoppedClientRefusesNewSubscriptions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		stop    func(*Client) error
		stopped bool
	}{
		{name: "Running"},
		{
			name:    "Close",
			stopped: true,
			stop: func(client *Client) error {
				client.Close()
				return nil
			},
		},
		{
			name:    "Drain",
			stopped: true,
			stop: func(client *Client) error {
				return client.Drain(5 * time.Second)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, err := ConnectOwningStream([]string{testnats.URL(t)})
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			const subject, durable = "notifications.github.acme.widgets.push.branch.main", "subscribe-after-stop"
			config := nats.ConsumerConfig{Durable: durable, DeliverSubject: client.Connection().NewInbox(), AckPolicy: nats.AckExplicitPolicy, FilterSubject: subject}
			if _, err := client.JS().AddConsumer(Stream, &config); err != nil {
				t.Fatalf("create the durable %s: %v", durable, err)
			}
			if tc.stop != nil {
				if err := tc.stop(client); err != nil {
					t.Fatalf("stop: %v", err)
				}
			}
			t.Cleanup(client.Close)

			for _, subscribe := range []struct {
				name string
				run  func() error
			}{
				{"Subscribe", func() error {
					_, err := client.Subscribe(PushConsumer{Stream: Stream, Name: durable, FilterSubject: subject}, func(*nats.Msg) {})
					return err
				}},
				{"SubscribeCore", func() error {
					_, err := client.SubscribeCore("notifications.role.close-after-stop", func(*nats.Msg) {})
					return err
				}},
			} {
				err := subscribe.run()
				if tc.stopped && !errors.Is(err, errStopped) {
					t.Fatalf("%s after %s: %v, want %v", subscribe.name, tc.name, err, errStopped)
				}
				if !tc.stopped && err != nil {
					t.Fatalf("%s while %s: %v", subscribe.name, tc.name, err)
				}
			}
		})
	}
}
