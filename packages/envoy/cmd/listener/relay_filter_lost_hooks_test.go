//go:build testhooks

package main

import (
	"context"
	"fmt"
	"net/http/httptest"
	"slices"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	filterLostSession = "ses_filter_lost"
	filterLostOther   = "notifications.team.filter-lost-other"

	filterLostDelivered = "a message delivered"
	filterLostNothing   = "nothing delivered"
	filterLostRemoved   = "nothing delivered, and the message removed since"
)

type filterLostRig struct {
	*outcomeRig
	standIn *sessionStandIn
}

func newFilterLostRig(t *testing.T, mode consumernames.Mode, topics ...string) *filterLostRig {
	t.Helper()
	return newFilterLostRigAfter(t, mode, func(*sessionConsumerRig) {}, topics...)
}

func newFilterLostRigAfter(t *testing.T, mode consumernames.Mode, prepare func(*sessionConsumerRig), topics ...string) *filterLostRig {
	t.Helper()
	url := testnats.URL(t)
	if mode == consumernames.ModeFresh {
		admin := testnats.Connect(t, url)
		if _, err := consumernames.CreateSessionBucket(testwait.Context(t), admin, bus.ConnRequester{Conn: admin}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 2}); err != nil {
			t.Fatalf("create the selection bucket: %v", err)
		}
	}
	named := []bus.ConnectOption{bus.WithConsumerNames(mode)}
	consumers := newSessionConsumerRigWithConnections(t, relayRigClient(t, url, named...), url, url, named, nil)
	r := &filterLostRig{outcomeRig: outcomeRigOver(relayRigOver(t, consumers, url, relayPauseFirst, relayPauseMax, nil))}
	prepare(consumers)
	r.relays.setOwned(endlessTerm())
	r.standIn = startSessionStandIn(t, url, filterLostSession, answerByPrefix)
	r.storeEvent(t, filterLostOther)
	r.subscribe(t, consumerRegistration(filterLostSession, "epoch-1", topics...))
	r.awaitStarted(t, filterLostSession)
	return r
}

func (r *filterLostRig) hearsOfAGap(t *testing.T, topic string) bool {
	t.Helper()
	var item contracts.Envelope
	if topic == "" {
		item, _ = storeAs(t, r.relayRig, filterLostSession, "done-")
	} else {
		item = listenerTestEnvelope(topic, "filter-lost-"+id.New())
		item.EventID = "done-" + id.New()
		if _, err := r.harness.client.JS().Publish(topic, marshalListenerEnvelope(t, item)); err != nil {
			t.Fatalf("store a message on %s: %v", topic, err)
		}
	}
	return r.standIn.next(t, item).msg.Header.Get(bus.RelayHeaderGap) == "true"
}

func (r *filterLostRig) registers(t *testing.T, topics ...string) (toldAGap bool) {
	t.Helper()
	answer := r.subscribe(t, consumerRegistration(filterLostSession, "epoch-1", topics...))
	if answer.Delivery == nil || answer.Delivery.Gap == nil {
		t.Fatalf("the registration was answered %s, want a delivery that says whether there is a gap", answer.raw)
	}
	return *answer.Delivery.Gap
}

func (r *filterLostRig) losesTheTopic(t *testing.T, before string) {
	t.Helper()
	older := []string{contracts.LegacyAgentSubject(filterLostSession), filterLostOther}
	if _, err := r.consumers.UpdateFilter(testwait.Context(t), filterLostSession, sessionConsumerFilter(filterLostSession, older)); err != nil {
		t.Fatalf("write an older list on another listener's behalf: %v", err)
	}
	_, lost := r.storeEvent(t, heldAddedMessage)
	if before == filterLostDelivered {
		if r.hearsOfAGap(t, "") {
			t.Fatal("the plant did not take: the session heard of a gap before anyone found the lost topic")
		}
		return
	}
	stands := func() *jetstream.ConsumerInfo {
		info, err := r.consumers.Info(testwait.Context(t), filterLostSession)
		if err != nil {
			t.Fatalf("read the consumer: %v", err)
		}
		return info
	}
	answer, err := r.harness.client.Connection().RequestWithContext(testwait.Context(t), "$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+stands().Name, []byte(`{"batch":1,"expires":200000000}`))
	if err != nil || answer.Header.Get("Status") != "408" {
		t.Fatalf("the plant did not take: a short pull was answered %+v (%v), want the 408 that the server sends after it has looked for a message", answer, err)
	}
	if before == filterLostRemoved {
		for seq := streamFirstSeq(t, r.harness.client); seq <= lost; seq++ {
			if err := r.harness.client.JS().DeleteMsg(bus.Stream, seq, natsgo.Context(testwait.Context(t))); err != nil {
				t.Fatalf("remove message %d from the stream: %v", seq, err)
			}
		}
	}
	if info := stands(); info.Delivered.Stream >= info.Config.OptStartSeq {
		t.Fatalf("the plant did not take: the consumer that starts at %d shows itself at %d, want nothing that says how far it looked", info.Config.OptStartSeq, info.Delivered.Stream)
	}
}

// A write that lands late, or that carries an older list, takes a topic that the session follows off its
// consumer, and a message on the topic goes by. Whoever finds that puts the topic back, and the session
// hears once that messages may be missing, also where the consumer has delivered nothing, so that the
// server does not show how far it looked. Controls: leave out the comparison with the stored row, take a
// consumer that has delivered nothing for one that has passed nothing, and leave out the stream's first
// sequence.
func TestAFilterThatLostATopicTellsAGap(t *testing.T) {
	t.Parallel()
	for _, mode := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		for _, row := range []struct {
			name  string
			finds func(t *testing.T, r *filterLostRig) (told bool)
		}{
			{name: "a registration", finds: func(t *testing.T, r *filterLostRig) bool {
				return r.registers(t, heldAdded, filterLostOther, "notifications.team.filter-lost-further")
			}},
			{name: "an unsubscribe of another topic", finds: func(t *testing.T, r *filterLostRig) bool {
				r.post(t, "/v1/interests/unsubscribe", fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, filterLostSession, filterLostOther))
				return false
			}},
			{name: "a repair", finds: func(t *testing.T, r *filterLostRig) bool {
				defer r.deps.consumers.locks.lock(filterLostSession)()
				repair := r.deps.consumers.repairRegistered(bus.WithLockHeld(testwait.Context(t)), r.deps, filterLostSession, repairFloor{}, repairAfterDelete)
				if repair.err != nil || !repair.confirmed {
					t.Fatalf("the plant did not take: the repair = %+v", repair)
				}
				return false
			}},
			{name: "the relay's restart", finds: func(t *testing.T, r *filterLostRig) bool {
				r.relays.registered(filterLostSession, true, r.deps.consumers.mark(), relayConsumerFloor{})
				testwait.Until(t, "the restart to put the topic back", func() ([]string, bool) {
					filters := r.filters(t, filterLostSession)
					return filters, slices.Contains(filters, heldAdded)
				})
				return false
			}},
		} {
			for _, before := range []string{filterLostDelivered, filterLostNothing, filterLostRemoved} {
				t.Run(fmt.Sprintf("%s names, %s, found by %s", mode, before, row.name), func(t *testing.T) {
					t.Parallel()
					r := newFilterLostRig(t, mode, heldAdded, filterLostOther)
					r.losesTheTopic(t, before)
					told := row.finds(t, r)
					if filters := r.filters(t, filterLostSession); !slices.Contains(filters, heldAdded) {
						t.Fatalf("the consumer follows %v, want the lost topic %s back", filters, heldAdded)
					}
					if heard := r.hearsOfAGap(t, heldAddedMessage); told == heard {
						t.Errorf("the registration told a gap: %t; the next frame told one: %t; want exactly one of the two", told, heard)
					}
					if r.hearsOfAGap(t, heldAddedMessage) || r.registers(t, heldAdded) {
						t.Error("the session heard of the same gap again")
					}
				})
			}
		}
	}
	for _, row := range []struct {
		name                   string
		registers, noResponder bool
	}{
		{name: "gets no answer, and the session registers before the relay restarts again", registers: true},
		{name: "reaches no server, and the relay restarts again at once", noResponder: true},
	} {
		t.Run("fixed names, a topic is followed while the restart's delete "+row.name, func(t *testing.T) {
			t.Parallel()
			r := newRestartRig(t, consumernames.ModeFixed)
			held, before, consumers, other := r.leavesMessage(t), r.info(t), r.deps.consumers.consumers, r.otherProcess(t, consumernames.ModeFixed)
			filters := append(slices.Clone(before.Config.FilterSubjects), heldAdded)
			var open *bus.SessionPull
			takesTo := func(seq uint64) {
				for taken := uint64(0); taken != seq; {
					msg, err := open.Next(testwait.Context(t))
					if err != nil {
						t.Fatalf("take message %d on another process's behalf: %v", seq, err)
					}
					taken = msg.StreamSeq
				}
			}
			passes := func() {
				r.storeEvent(t, heldAddedMessage)
				_, last := storeAs(t, r.relayRig, landedCreateSession, "later-")
				takesTo(last)
				open.Stop()
			}
			consumers.SetRequeueHold(func(context.Context) error {
				consumers.SetRequeueHold(nil)
				var err error
				if open, err = other.Pull(testwait.Context(t), landedCreateSession, before.Name, nil, bus.PullRequeued(bus.SessionConsumerMaxAckPending)); err != nil {
					t.Fatalf("pull on another process's behalf: %v", err)
				}
				t.Cleanup(open.Stop)
				takesTo(held)
				r.follows(t, heldAdded)
				if start, err := other.Ensure(testwait.Context(t), landedCreateSession, filters, 0); err != nil || !slices.Contains(r.info(t).Config.FilterSubjects, heldAdded) {
					t.Fatalf("the plant did not take: the registration at the other process = %+v, %v, and the consumer follows %v", start, err, r.info(t).Config.FilterSubjects)
				}
				r.requests(t, true)
				return nil
			})
			var failed landedRestart
			if row.noResponder {
				consumers.SetDeleteSendFault(func(string) error {
					consumers.SetDeleteSendFault(nil)
					passes()
					return natsgo.ErrNoResponders
				})
				failed = r.restart(t)
			} else {
				failed = r.restartWithheld(t, r.stall, "$JS.API.CONSUMER.DELETE."+bus.Stream, func() []byte {
					passes()
					r.fake.Set(r.fake.Now().Add(relayRestartCallBudget()))
					return nil
				})
			}
			if stands := r.info(t); failed.pull != nil || !stands.Created.Equal(before.Created) {
				t.Fatalf("the plant did not take: the restart = %+v, want no pull and the old consumer", failed)
			}
			told := r.deps.consumers.gaps.owesTopicGap(landedCreateSession)
			if row.registers {
				answer := r.subscribe(t, consumerRegistration(landedCreateSession, "epoch-1", heldAdded))
				told = answer.Delivery != nil && answer.Delivery.Gap != nil && *answer.Delivery.Gap
			}
			if stands := r.info(t); !slices.Contains(stands.Config.FilterSubjects, heldAdded) {
				t.Fatalf("the consumer follows %v, want the topic %s back", stands.Config.FilterSubjects, heldAdded)
			}
			if !told {
				t.Error("the message on the followed topic went by, and nobody tells the session of a gap")
			}
		})
	}
}

// While it is not known which path serves the session, a relay that finds a topic off the consumer waits
// and changes nothing. Another listener can put the topic back before that relay goes on, and the session
// still hears once that messages may be missing. Control: leave out the comparison where the relay waits.
func TestALostTopicThatAnotherListenerPutsBackTellsAGap(t *testing.T) {
	t.Parallel()
	for _, mode := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		t.Run(fmt.Sprintf("%s names", mode), func(t *testing.T) {
			t.Parallel()
			var records *moveRecords
			r := newFilterLostRigAfter(t, mode, func(rig *sessionConsumerRig) {
				records = followMoves(t, rig)
				records.look(t)
			}, heldAdded, filterLostOther)
			follows := r.filters(t, filterLostSession)
			r.losesTheTopic(t, filterLostDelivered)
			records.reads.fail.Store(true)
			r.relays.registered(filterLostSession, true, r.deps.consumers.mark(), relayConsumerFloor{})
			waitFor(t, "the relay to wait for the path", func() bool {
				return len(linesIn(r.harness.logs.String(), relayLacksATopic, map[string]any{"session_id": filterLostSession})) > 0
			})
			r.fake.AwaitArmedAt(t, "the relay's wait before it looks again", r.fake.Now().Add(relayRetryFirst))
			if filters := r.filters(t, filterLostSession); slices.Contains(filters, heldAdded) {
				t.Fatalf("the plant did not take: the consumer follows %v, want it without %s", filters, heldAdded)
			}
			if _, err := r.consumers.UpdateFilter(testwait.Context(t), filterLostSession, follows); err != nil {
				t.Fatalf("put the topic back on another listener's behalf: %v", err)
			}
			records.reads.fail.Store(false)
			r.fake.Advance(relayRetryFirst)
			if !r.hearsOfAGap(t, heldAddedMessage) {
				t.Error("the relay had found the topic off the consumer, and the session heard of no gap")
			}
			if r.hearsOfAGap(t, heldAddedMessage) {
				t.Error("the session heard of the same gap again")
			}
		})
	}
}

// A topic that the session starts to follow was on no list before, so no message on it is missing.
// Controls: compare the consumer's filter with the topics that the registration is about to store, and
// take every message stored since the consumer's start for one on the topic.
func TestAnOrdinaryFollowTellsNoGap(t *testing.T) {
	t.Parallel()
	for _, mode := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		t.Run(fmt.Sprintf("%s names", mode), func(t *testing.T) {
			t.Parallel()
			r := newFilterLostRig(t, mode, filterLostOther)
			r.hearsOfAGap(t, "")
			if r.registers(t, filterLostOther, heldAdded) || r.hearsOfAGap(t, heldAddedMessage) {
				t.Error("the session was told of a gap when it followed a further topic")
			}
		})
	}
	t.Run("fixed names, while the session's first create is in flight", func(t *testing.T) {
		t.Parallel()
		rig, clock, _, start := heldCreateRig(t)
		rig.deps.consumers.gaps = &gapNotices{delivery: rig.deps.consumers}
		landed := make(chan string, 1)
		rig.deps.consumers.afterLand = func(sessionID string) { landed <- sessionID }
		held := holdCreates(t, rig, filterLostSession, nil)
		answers := make(chan *httptest.ResponseRecorder, 1)
		registerInBackground(rig, filterLostSession, answers)
		testwait.Receive(t, "the registration's create to reach the hub", held.entered)
		clock.AwaitArmedAt(t, "the registration's grace for its create", start.Add(consumerCreateGrace))
		clock.Advance(consumerCreateGrace)
		testwait.Receive(t, "the registration's answer while its create is held", answers)
		rig.subscribe(t, consumerRegistration(filterLostSession, "epoch-1", heldAdded))
		if _, err := rig.harness.client.JS().Publish(filterLostOther, marshalListenerEnvelope(t, listenerTestEnvelope(filterLostOther, "filter-lost-"+id.New()))); err != nil {
			t.Fatalf("store a message on a topic that the session does not follow: %v", err)
		}
		held.let()
		testwait.Receive(t, "the create's landing to return", landed)
		if filters := rig.filters(t, filterLostSession); !slices.Contains(filters, heldAdded) {
			t.Fatalf("the landed consumer follows %v, want the topic %s", filters, heldAdded)
		}
		if answer := rig.subscribe(t, consumerRegistration(filterLostSession, "epoch-1", heldAdded)); *answer.Delivery.Gap {
			t.Errorf("the next registration was answered %s, want no gap", answer.raw)
		}
	})
}
