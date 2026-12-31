//go:build natslive

package main

import (
	"context"
	"fmt"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// On the pinned hub server, under the grant of a shared listener (natsgrant.ListenerHost), a pull
// request that a lost listener left below the lineage's relay inbox delivers to the subscriptions
// of the listener that adopts it, its capture's and its pull's, which the grant's inbox
// subscription (_INBOX.>) admits: the adopting pull hands the message on and acknowledges it, and
// the server logs no permissions violation.
func TestTheHubGrantAdmitsTheAdoptedRelayInbox(t *testing.T) {
	t.Parallel()
	const machine = "example-shared"
	hub := startEdgeLiveHub(t, map[string]natsgrant.Permissions{
		"lost":             natsgrant.ListenerHost(machine, storeWords),
		"adopter":          natsgrant.ListenerHost(machine, storeWords),
		"example-dispatch": natsgrant.Dispatch("example-dispatch", storeWords),
	}, "example-dispatch", nil)
	connect := func(name string) *bus.SessionConsumers {
		consumers, err := bus.ConnectSessionConsumers([]string{hub.uri}, 0, nil, bus.WithName(name), bus.WithEnvironment(testnats.SeedOnly(hub.seeds[name])))
		if err != nil {
			t.Fatalf("connect %s's session consumers: %v", name, err)
		}
		t.Cleanup(consumers.Close)
		return consumers
	}
	lost, adopter := connect("lost"), connect("adopter")
	ctx := testwait.Context(t)
	const session = "ses_live_adopted"
	filters := []string{contracts.LegacyAgentSubject(session)}
	created, err := adopter.Ensure(ctx, session, filters, 0)
	if err != nil {
		t.Fatalf("ensure the session's consumer: %v", err)
	}
	lineage := relayInboxPrefix(adopter.NewInbox()) + "." + newRelayInbox() + "." + created.Name
	copies := make(chan *natsgo.Msg, 8)
	if _, err := adopter.SubscribeCopies(lineage+".*", func(msg *natsgo.Msg) { copies <- msg }); err != nil {
		t.Fatalf("subscribe the capture below the lineage's inbox: %v", err)
	}
	lostPull, err := lost.Pull(ctx, session, created.Name, bus.PullInbox(lineage))
	if err != nil {
		t.Fatalf("the lost listener's pull: %v", err)
	}
	adopting, err := adopter.Pull(ctx, session, created.Name, bus.PullInbox(lineage), bus.PullDeferred())
	if err != nil {
		t.Fatalf("the adopting pull: %v", err)
	}
	defer adopting.Stop()
	lostPull.Stop()
	start, err := adopter.RestartAtFloorDroppingRequests(ctx, session, filters, bus.RestartAdopting(func(context.Context, bus.PendingDeliveries) bool { return false }))
	if err != nil || start.Created {
		t.Fatalf("restart = %+v, %v; want the consumer kept with the lost listener's request", start, err)
	}
	if info, err := adopter.Info(ctx, session); err != nil || info.NumWaiting != 1 {
		t.Fatalf("consumer info = %+v, %v; want the lost listener's one request waiting", info, err)
	}
	stored, err := hub.dispatch.JS().Publish(filters[0], []byte("adopted"))
	if err != nil {
		t.Fatalf("store the session's message: %v", err)
	}
	copied := testwait.Receive(t, "the capture's copy of the delivery to the lost listener's request", copies)
	if meta, err := copied.Metadata(); err != nil || meta.Sequence.Stream != stored.Sequence {
		t.Fatalf("the capture's copy is %+v (%v), want the delivery of the message stored at %d", meta, err, stored.Sequence)
	}
	if err := adopting.Adopt(ctx, start, nil); err != nil {
		t.Fatalf("adopt: %v", err)
	}
	msg, err := adopting.Next(ctx)
	if err != nil || msg.StreamSeq != stored.Sequence {
		t.Fatalf("the adopting pull handed on the message stored at %d (%v), want the one at %d", msg.StreamSeq, err, stored.Sequence)
	}
	if err := msg.Ack(); err != nil {
		t.Fatalf("acknowledge the adopted delivery: %v", err)
	}
	if info := waitInfo(t, adopter, session); info.NumAckPending != 0 {
		t.Fatalf("after the acknowledgement %d messages await one, want none", info.NumAckPending)
	}
	if found := hub.violations(t); len(found) > 0 {
		t.Fatalf("the hub server logged permissions violations: %v", found)
	}
	if _, err := adopter.SubscribeCopies("_DENIED_CONTROL.>", func(*natsgo.Msg) {}); err != nil {
		t.Fatalf("subscribe the control: %v", err)
	}
	testwait.Until(t, "the hub server to log the control's refused subscription", func() (string, bool) {
		found := hub.violations(t)
		return fmt.Sprint(found), len(found) > 0
	})
}

func waitInfo(t *testing.T, consumers *bus.SessionConsumers, session string) *jetstream.ConsumerInfo {
	t.Helper()
	var info *jetstream.ConsumerInfo
	testwait.Until(t, "the consumer of "+session+" to hold no message awaiting an acknowledgement", func() (string, bool) {
		var err error
		info, err = consumers.Info(testwait.Context(t), session)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("%d await one", info.NumAckPending), info.NumAckPending == 0
	})
	return info
}
