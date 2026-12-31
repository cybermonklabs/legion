package main

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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

// The server can keep its end of a lost connection, and with it the old pull's request. Where the
// term ended meanwhile, the next term's relay of the same listener must not leave that request the
// session's next message.
func TestTheNextTermDropsAPullRequestThatThisListenerLost(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name            string
		atHandOver, end func(t *testing.T, rig *termEndRig)
	}{
		{
			name: "the link came back before the hand-over, which the server confirms on the new connection",
			atHandOver: func(t *testing.T, rig *termEndRig) {
				rig.link.KeepServerEnds()
				conn := rig.pulling.Connection()
				before := conn.Stats().Reconnects
				if err := rig.deps.consumers.consumers.ForceReconnect(); err != nil {
					t.Errorf("reconnect the session-consumer connection: %v", err)
				}
				if !testwait.Holds(10*time.Second, 10*time.Millisecond, func() bool { return conn.IsConnected() && conn.Stats().Reconnects > before }) {
					t.Error("the session-consumer connection did not come back")
				}
			},
			end: func(*testing.T, *termEndRig) {},
		},
		{
			name:       "the server never confirmed the hand-over, and the link is lost after it",
			atHandOver: func(_ *testing.T, rig *termEndRig) { rig.link.Freeze() },
			end: func(_ *testing.T, rig *termEndRig) {
				rig.link.ForgetClients()
				rig.link.Restore()
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newTermEndRig(t, func(rig *termEndRig) { row.atHandOver(t, rig) })
			rig.endTerm(t)
			row.end(t, rig)
			before := rig.consumer(t, "the lost pull's request to wait alone", waitingRequests(1))

			rig.relays.setOwned(endlessTerm())
			after := rig.consumer(t, "the next term's relay to pull", func(info *jetstream.ConsumerInfo) bool {
				return info.NumWaiting == 2 || info.NumWaiting == 1 && !info.Created.Equal(before.Created)
			})
			item, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(rig.sessionID))
			requireFrames(t, rig.standIn.collect(t, 1, bus.SessionConsumerAckWait/3), item)
			if after.Created.Equal(before.Created) {
				t.Errorf("the next term kept the consumer of %s beside the lost pull's request", before.Created)
			}
		})
	}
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

func TestATermEndSeenAtTheRelayLoopTopEndsThePullPastTheTerm(t *testing.T) {
	t.Parallel()
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	sessionID := "ses_relay_loop_top_" + id.New()
	termCtx, endTerm := context.WithCancel(context.Background())
	t.Cleanup(endTerm)
	var once sync.Once
	rig.relays.afterFrameSent = func(sent string, pulling context.Context) {
		if sent != sessionID {
			return
		}
		once.Do(func() {
			endTerm()
			select {
			case <-pulling.Done():
			case <-testwait.Context(t).Done():
			}
		})
	}
	var pastTerm, drained atomic.Bool
	rig.relays.pastTermBegins = func(ended string) {
		if ended == sessionID {
			pastTerm.Store(true)
		}
	}
	rig.deps.consumers.consumers.SetDrainObserver(func() { drained.Store(true) })
	rig.relays.setOwned(&relayTerm{ctx: termCtx})
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	item, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	requireFrames(t, standIn.receive(t, 1), item)
	restarted := func() bool {
		return strings.Contains(rig.harness.logs.String(), "session relay did not restart the session's consumer")
	}
	waitFor(t, "the relay to detach its pull past the term, or to restart", func() bool {
		return pastTerm.Load() && drained.Load() || restarted()
	})
	if restarted() || !pastTerm.Load() || !drained.Load() {
		t.Fatalf("after the term ended between a frame and the next pull: pastTerm reached %v, pull detached %v, restart tried %v; want pastTerm and the detach with no rewind or restart",
			pastTerm.Load(), drained.Load(), restarted())
	}
}
