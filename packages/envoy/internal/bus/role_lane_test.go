package bus_test

import (
	"os"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const roleLaneMachine = "example machine"

func requireRoleMessage(t *testing.T, uri string, received <-chan string) {
	t.Helper()
	publisher, err := bus.Dial("role-publisher", []string{uri}, os.LookupEnv)
	if err != nil {
		t.Fatalf("connect the publisher: %v", err)
	}
	t.Cleanup(publisher.Close)
	const topic = contracts.RoleTopicPrefix + "reviewer"
	if err := publisher.Publish(topic, []byte("{}")); err != nil {
		t.Fatalf("publish: %v", err)
	}
	if err := publisher.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush: %v", err)
	}
	if got := testwait.Receive(t, "the role lane to receive the role message", received); got != topic {
		t.Fatalf("the role lane received %s, want %s", got, topic)
	}
}

func TestRoleLaneSubscribesInTheSharedQueueGroup(t *testing.T) {
	// Not parallel: it changes something the whole process shares: it calls t.Setenv (NATS_NKEY_SEED).
	seed, public := testnats.User(t)
	_, uri := testnats.StartConfig(t, testnats.SubscribeGrantConfig(public, "_INBOX.>", contracts.RoleTopicPrefix+"> "+bus.RoleLaneQueue), []string{"-js"}, false)
	t.Setenv("NATS_NKEY_SEED", seed)
	received := make(chan string, 1)
	lane, queue, err := bus.ConnectRoleLane([]string{uri}, roleLaneMachine, func(msg *natsgo.Msg) { received <- msg.Subject })
	if err != nil {
		t.Fatalf("connect the role lane: %v", err)
	}
	t.Cleanup(lane.Close)
	if queue != bus.RoleLaneQueue {
		t.Fatalf("the role lane subscribed in %q, want %q", queue, bus.RoleLaneQueue)
	}
	if !lane.CoreSubOK("notifications.role.>") {
		t.Fatal("CoreSubOK is false for the accepted role lane")
	}
	requireRoleMessage(t, uri, received)
}

func TestRoleLaneFallsBackToTheMachinesQueueGroupWhenTheSharedOneIsRefused(t *testing.T) {
	// Not parallel: it changes something the whole process shares: it calls t.Setenv (NATS_NKEY_SEED).
	seed, public := testnats.User(t)
	machineQueue := bus.ListenerQueue(roleLaneMachine)
	_, uri := testnats.StartConfig(t, testnats.SubscribeGrantConfig(public, "_INBOX.>", contracts.RoleTopicPrefix+"> "+machineQueue), []string{"-js"}, false)
	t.Setenv("NATS_NKEY_SEED", seed)
	received := make(chan string, 1)
	lane, queue, err := bus.ConnectRoleLane([]string{uri}, roleLaneMachine, func(msg *natsgo.Msg) { received <- msg.Subject })
	if err != nil {
		t.Fatalf("connect the role lane: %v", err)
	}
	t.Cleanup(lane.Close)
	if queue != machineQueue {
		t.Fatalf("the role lane subscribed in %q, want the machine's %q", queue, machineQueue)
	}
	if !lane.CoreSubOK("notifications.role.>") {
		t.Fatal("CoreSubOK is false for the role lane in the machine's group")
	}
	requireRoleMessage(t, uri, received)
}

func TestRoleLaneWithNeitherQueueGroupGrantedIsAnError(t *testing.T) {
	// Not parallel: it changes something the whole process shares: it calls t.Setenv (NATS_NKEY_SEED).
	seed, public := testnats.User(t)
	_, uri := testnats.StartConfig(t, testnats.SubscribeGrantConfig(public, "_INBOX.>"), []string{"-js"}, false)
	t.Setenv("NATS_NKEY_SEED", seed)
	if lane, _, err := bus.ConnectRoleLane([]string{uri}, roleLaneMachine, func(*natsgo.Msg) {}); err == nil {
		lane.Close()
		t.Fatal("ConnectRoleLane succeeded for a user granted no role-lane queue group")
	}
}

// If this test fails because it is brittle, delete it.
func TestClientCountsSlowConsumers(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	client, err := bus.Connect([]string{uri})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	const topic = "notifications.team.slow"
	sub, err := client.SubscribeCore(topic, func(*natsgo.Msg) { <-release })
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	if err := sub.SetPendingLimits(1, -1); err != nil {
		t.Fatalf("narrow the pending limits: %v", err)
	}
	if err := client.Conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush: %v", err)
	}
	publisher := testnats.Connect(t, uri)
	t.Cleanup(publisher.Close)
	for range 3 {
		if err := publisher.Publish(topic, []byte("{}")); err != nil {
			t.Fatalf("publish: %v", err)
		}
	}
	if err := publisher.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the publishes: %v", err)
	}
	waitFor(t, "the client to count the slow consumer", func() bool { return client.SlowConsumers() == 1 })
}
