package rolelane_test

import (
	"os"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/rolelane"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const roleLaneMachine = "example machine"

// requireRoleMessage publishes a role message as another connection of the same user and requires
// the lane's handler to receive it, waiting for it bounded only by the test binary's deadline
// (testwait.Receive).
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
	if err := publisher.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	if got := testwait.Receive(t, "the role lane to receive the role message", received); got != topic {
		t.Fatalf("the role lane received %s, want %s", got, topic)
	}
}

// A user granted the shared role-lane queue group subscribes in it.
func TestRoleLaneSubscribesInTheSharedQueueGroup(t *testing.T) {
	// Not parallel: it changes something the whole process shares: it calls t.Setenv (NATS_NKEY_SEED).
	seed, public := testnats.User(t)
	_, uri := testnats.StartConfig(t, testnats.SubscribeGrantConfig(public, "_INBOX.>", contracts.RoleTopicPrefix+"> "+bus.RoleLaneQueue), []string{"-js"}, false)
	t.Setenv("NATS_NKEY_SEED", seed)
	received := make(chan string, 1)
	lane, queue, err := rolelane.ConnectRoleLane([]string{uri}, roleLaneMachine, func(msg *natsgo.Msg) { received <- msg.Subject })
	if err != nil {
		t.Fatalf("connect the role lane: %v", err)
	}
	t.Cleanup(lane.Close)
	if queue != bus.RoleLaneQueue {
		t.Fatalf("the role lane subscribed in %q, want %q", queue, bus.RoleLaneQueue)
	}
	if !lane.CoreSubOK() {
		t.Fatal("CoreSubOK is false for the accepted role lane")
	}
	requireRoleMessage(t, uri, received)
}

// A user whose grant predates the shared group, holding only its machine's role-lane queue entry,
// is refused the shared group, and the lane subscribes in the machine's group instead and receives
// role messages there.
func TestRoleLaneFallsBackToTheMachinesQueueGroupWhenTheSharedOneIsRefused(t *testing.T) {
	// Not parallel: it changes something the whole process shares: it calls t.Setenv (NATS_NKEY_SEED).
	seed, public := testnats.User(t)
	machineQueue := bus.ListenerQueue(roleLaneMachine)
	_, uri := testnats.StartConfig(t, testnats.SubscribeGrantConfig(public, "_INBOX.>", contracts.RoleTopicPrefix+"> "+machineQueue), []string{"-js"}, false)
	t.Setenv("NATS_NKEY_SEED", seed)
	received := make(chan string, 1)
	lane, queue, err := rolelane.ConnectRoleLane([]string{uri}, roleLaneMachine, func(msg *natsgo.Msg) { received <- msg.Subject })
	if err != nil {
		t.Fatalf("connect the role lane: %v", err)
	}
	t.Cleanup(lane.Close)
	if queue != machineQueue {
		t.Fatalf("the role lane subscribed in %q, want the machine's %q", queue, machineQueue)
	}
	if !lane.CoreSubOK() {
		t.Fatal("CoreSubOK is false for the role lane in the machine's group")
	}
	requireRoleMessage(t, uri, received)
}

// A user granted neither group gets an error, not a lane that delivers nothing.
func TestRoleLaneWithNeitherQueueGroupGrantedIsAnError(t *testing.T) {
	// Not parallel: it changes something the whole process shares: it calls t.Setenv (NATS_NKEY_SEED).
	seed, public := testnats.User(t)
	_, uri := testnats.StartConfig(t, testnats.SubscribeGrantConfig(public, "_INBOX.>"), []string{"-js"}, false)
	t.Setenv("NATS_NKEY_SEED", seed)
	if lane, _, err := rolelane.ConnectRoleLane([]string{uri}, roleLaneMachine, func(*natsgo.Msg) {}); err == nil {
		lane.Close()
		t.Fatal("ConnectRoleLane succeeded for a user granted no role-lane queue group")
	}
}
