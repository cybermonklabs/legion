package main

import (
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/id"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
)

type termEndRig struct {
	*relayRig
	link      *testnats.Proxy
	pulling   *bus.Client
	sessionID string
	standIn   *sessionStandIn
}

// newTermEndRig relays an idle session under a term whose end runs atHandOver before the session's
// pull is first detached. Each later change of the term first forgets the ended runs it may forget.
func newTermEndRig(t *testing.T, atHandOver func(rig *termEndRig)) *termEndRig {
	t.Helper()
	url := testnats.URL(t)
	link := testnats.StartProxy(t, url)
	rig := &termEndRig{link: link, sessionID: "ses_relay_term_end_" + id.New()}
	dial := []bus.ConnectOption{bus.WithStartCheck(func(client *bus.Client) error {
		rig.pulling = client
		return nil
	})}
	rig.relayRig = relayRigOver(t, newSessionConsumerRigWithConnections(t, relayRigClient(t, url), url, link.URL(), nil, dial), url, relayPauseFirst, relayPauseMax, nil)
	var once sync.Once
	beforeDetach := func(handed string) {
		if handed == rig.sessionID {
			once.Do(func() { atHandOver(rig) })
		}
	}
	rig.relays.pastTermBegins = beforeDetach
	rig.relays.handOverBegins = func(handed string, reason relayCancelReason) {
		if reason == relayCancelTermEnded {
			beforeDetach(handed)
		}
	}
	rig.relays.beforeOwnershipDrain = rig.relays.pruneStopped
	rig.relays.setOwned(endlessTerm())
	rig.standIn = startSessionStandIn(t, url, rig.sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(rig.sessionID, "epoch-1"))
	first, seq := rig.storeEvent(t, contracts.LegacyAgentSubject(rig.sessionID))
	requireFrames(t, rig.standIn.receive(t, 1), first)
	awaitAcked(t, rig.consumers, rig.sessionID, seq)
	return rig
}

func (r *termEndRig) endTerm(t *testing.T) {
	t.Helper()
	r.relays.clearOwned(nil)
	waitFor(t, "the ended term's hand-over of the session", func() bool {
		whole, failed := relayHandOverLines(relayCancelTermEnded)
		logs := r.harness.logs.String()
		return strings.Contains(logs, whole) || strings.Contains(logs, failed)
	})
	if !r.relays.runs.wait(testwait.Context(t)) {
		t.Fatal("the ended term's run did not return")
	}
}

func (r *termEndRig) consumer(t *testing.T, what string, is func(*jetstream.ConsumerInfo) bool) *jetstream.ConsumerInfo {
	t.Helper()
	return testwait.Until(t, what, func() (*jetstream.ConsumerInfo, bool) {
		info, err := r.consumers.Info(testwait.Context(t), r.sessionID)
		if err != nil && !errors.Is(err, bus.ErrSessionConsumerNotFound) {
			t.Fatalf("read the consumer of %s: %v", r.sessionID, err)
		}
		return info, err == nil && is(info)
	})
}

func waitingRequests(n int) func(*jetstream.ConsumerInfo) bool {
	return func(info *jetstream.ConsumerInfo) bool { return info.NumWaiting == n }
}

// A term whose hand-over the server confirmed on the pull's own connection left no request, so one
// that waits on the consumer is another listener's, and the next term keeps the consumer beside it.
func TestTheNextTermKeepsTheConsumerAfterACleanEnd(t *testing.T) {
	t.Parallel()
	rig := newTermEndRig(t, func(*termEndRig) {})
	rig.endTerm(t)
	before := rig.consumer(t, "the ended term's request to go", waitingRequests(0))
	name, _ := bus.SessionConsumerName(rig.sessionID)
	other, err := rig.consumers.Pull(testwait.Context(t), rig.sessionID, name, nil)
	if err != nil {
		t.Fatalf("pull %s as another listener: %v", rig.sessionID, err)
	}
	t.Cleanup(other.Stop)
	rig.consumer(t, "the other listener's request to wait", waitingRequests(1))

	rig.relays.setOwned(endlessTerm())
	after := rig.consumer(t, "the next term's relay to pull", func(info *jetstream.ConsumerInfo) bool {
		return info.NumWaiting == 2 || !info.Created.Equal(before.Created)
	})
	if !after.Created.Equal(before.Created) {
		t.Fatalf("the consumer was made again at %s, want the one of %s kept", after.Created, before.Created)
	}
}
