//go:build testhooks

package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/id"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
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
		if _, err := consumernames.CreateSessionBucket(testwait.Context(t), admin, bustest.ConnRequester{Conn: admin}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 2}); err != nil {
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

func (r *filterLostRig) restartFindsTheTopic(t *testing.T) {
	t.Helper()
	r.relays.registered(filterLostSession, true, r.deps.consumers.mark(), relayConsumerFloor{})
	testwait.Until(t, "the restart to put the topic back", func() ([]string, bool) {
		filters := r.filters(t, filterLostSession)
		return filters, slices.Contains(filters, heldAdded)
	})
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
			{name: "a registration of a client that confirms gaps", finds: func(t *testing.T, r *filterLostRig) bool {
				answer := r.subscribe(t, confirmingRegistration(t, filterLostSession, nil))
				return answer.Delivery != nil && answer.Delivery.Gap != nil && *answer.Delivery.Gap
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
				r.restartFindsTheTopic(t)
				return false
			}},
		} {
			histories := []string{filterLostDelivered}
			if row.name == "a registration" {
				histories = append(histories, filterLostNothing, filterLostRemoved)
			}
			for _, before := range histories {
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

// A frame that reaches nobody tells nobody, so the gap of a lost topic that it carried is still owed when
// the session comes back. Control: take the gap for told once the frame is published.
func TestALostTopicsGapThatReachedNobodyIsToldWhenTheSessionReturns(t *testing.T) {
	t.Parallel()
	for _, mode := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		for _, framed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s names, a frame while the session is away: %t", mode, framed), func(t *testing.T) {
				t.Parallel()
				r := newFilterLostRig(t, mode, heldAdded, filterLostOther)
				r.losesTheTopic(t, filterLostDelivered)
				r.standIn.close()
				r.restartFindsTheTopic(t)
				if framed {
					wire := make(chan *natsgo.Msg, 16)
					watch := testnats.Connect(t, r.url)
					if _, err := watch.ChanSubscribe(bus.DeliverSubject(filterLostSession), wire); err != nil {
						t.Fatalf("watch the session's subject: %v", err)
					}
					if err := watch.Flush(); err != nil {
						t.Fatalf("flush the watch: %v", err)
					}
					storeAs(t, r.relayRig, filterLostSession, "done-")
					if sent := testwait.Receive(t, "the frame that reaches nobody", wire); sent.Header.Get(bus.RelayHeaderGap) != "true" {
						t.Fatalf("the plant did not take: the frame carries %v, want the gap", sent.Header)
					}
				}
				r.standIn = startSessionStandIn(t, r.url, filterLostSession, answerByPrefix)
				answer := r.subscribe(t, consumerRegistration(filterLostSession, "epoch-2", heldAdded, filterLostOther))
				told := answer.Delivery != nil && answer.Delivery.Gap != nil && *answer.Delivery.Gap
				if framed {
					told = r.standIn.receive(t, 1)[0].msg.Header.Get(bus.RelayHeaderGap) == "true" || told
				}
				if !told && !r.hearsOfAGap(t, heldAddedMessage) {
					t.Error("a message on the lost topic went by, and the session that came back heard of no gap")
				}
			})
		}
	}
}

// The session's receipt of the frame that carried a lost topic's gap settles the gap. A nak settles
// nothing, since a client that is closed sends it before it tells its host of the gap, and neither does a
// relay socket that withholds the frame and answers for the session. Controls: take a nak, and a socket's
// answer, for a receipt.
func TestTheAnswerToTheFrameDecidesWhetherALostTopicsGapWasTold(t *testing.T) {
	t.Parallel()
	withheld := map[string]string{relayHeaderAnswer: relayAnswerWithheld, relayHeaderAnswerReason: withheldProjectNotHeld, relayHeaderWithheld: "true"}
	for _, row := range []struct {
		name, reply string
		marks       map[string]string
		told        bool
	}{
		{"the session received it", bus.RelayReplyReceived, nil, true},
		{"the session works on it", bus.RelayReplyProgress, nil, true},
		{"the session is done with it", bus.RelayReplyDone, nil, true},
		{"the session refused it", bus.RelayReplyNak, nil, false},
		{"a socket withheld it and gives it back", bus.RelayReplyNak, withheld, false},
		{"a socket withheld it for good", bus.RelayReplyDone, withheld, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newEdgeOutcomeRig(t)
			rig.relays.setOwned(endlessTerm())
			standIn := startSessionStandIn(t, rig.url, filterLostSession, answerByPrefix)
			rig.register(t, filterLostSession)
			rig.awaitStarted(t, filterLostSession)
			rig.relays.gaps.oweTopicGap(filterLostSession)
			message, _ := storeAs(t, rig.relayRig, filterLostSession, "silent-")
			frame := standIn.next(t, message)
			requireFrameGap(t, frame, true)
			standIn.replyMarked(t, frame, row.reply, row.marks)
			testwait.Until(t, "the relay to take the answer", func() (gapAccount, bool) {
				rig.relays.gaps.mu.Lock()
				defer rig.relays.gaps.mu.Unlock()
				account := rig.relays.gaps.sessions[filterLostSession]
				return account, account.topicFrame == nil
			})
			storeAs(t, rig.relayRig, filterLostSession, "done-")
			requireFrameGap(t, standIn.receive(t, 1)[0], !row.told)
		})
	}
}

// A restart forgets the frame that carried a lost topic's gap. Where the session had received the frame,
// the restart owes the gap no second time. Control: owe the gap again for each frame that a restart
// forgets.
func TestARestartAfterTheSessionReceivedALostTopicsGapTellsItNoSecondTime(t *testing.T) {
	t.Parallel()
	r := newFilterLostRig(t, consumernames.ModeFixed, heldAdded, filterLostOther)
	r.losesTheTopic(t, filterLostDelivered)
	r.restartFindsTheTopic(t)
	message, _ := storeAs(t, r.relayRig, filterLostSession, "open-")
	heard := r.standIn.next(t, message)
	requireFrameGap(t, heard, true)
	requireAnswerGap(t, r.subscribe(t, consumerRegistration(filterLostSession, "epoch-2", heldAdded, filterLostOther)), false)
	again := r.standIn.receive(t, 1)[0]
	if again.seq != heard.seq || again.msg.Reply == heard.msg.Reply {
		t.Fatalf("the plant did not take: the frame after the restart is %d on %s, want the restart's copy of %d", again.seq, again.msg.Reply, heard.seq)
	}
	if again.msg.Header.Get(bus.RelayHeaderGap) == "true" || r.hearsOfAGap(t, heldAddedMessage) {
		t.Error("the session had received the frame with the gap, and heard of the same gap again")
	}
}

// A probe sends its frame again without the gap where the session has confirmed the key beside it since.
// An answer to that copy does not show that the session heard of the lost topic, so the listener owes its
// gap from then on. Control: leave the gap with the probe's frame.
func TestAProbeThatTakesTheGapOffLeavesALostTopicsGapOwed(t *testing.T) {
	t.Parallel()
	rig := newNoticeOutcomeRig(t, newNoticeAckWindow(t), nil)
	standIn := startSessionStandIn(t, rig.url, filterLostSession, nil)
	registerPastItsStartAs(t, rig.relayRig, confirmingRegistration(t, filterLostSession, nil))
	rig.relays.gaps.oweTopicGap(filterLostSession)
	rig.relays.setOwned(endlessTerm())
	message, _ := storeAs(t, rig.relayRig, filterLostSession, "silent-")
	first := standIn.next(t, message)
	requireFrameGap(t, first, true)
	sequence, err := strconv.ParseUint(first.msg.Header.Get(bus.RelayHeaderGapStreamSeq), 10, 64)
	if err != nil || rig.relays.gaps.owesTopicGap(filterLostSession) {
		t.Fatalf("the plant did not take: the frame carries %v (%v), want both gaps on it", first.msg.Header, err)
	}
	key := &listenerwire.GapKey{StreamID: first.msg.Header.Get(bus.RelayHeaderGapStreamID), Sequence: sequence}
	expireReceiptWaitIntoPause(t, rig.fake, relayPauseFirst)
	requireAnswerGap(t, rig.subscribe(t, confirmingRegistration(t, filterLostSession, key)), false)
	probe := standIn.next(t, message)
	if probe.msg.Reply != first.msg.Reply {
		t.Fatalf("the plant did not take: the copy after the pause came on %s, want the probe's on %s", probe.msg.Reply, first.msg.Reply)
	}
	requireFrameGap(t, probe, false)
	if !rig.relays.gaps.owesTopicGap(filterLostSession) {
		t.Error("the probe went out without the gap of the lost topic, and the listener does not owe it")
	}
}

// A listener whose copy of the session's row is behind puts a lost topic back because the session asks for
// it, and plans it as a topic that the session starts to follow. The stored row says that the session
// followed it before, so the session hears of the gap, also from its next registration where this one is
// never answered. Controls: judge by the planned row, and take a stored row that cannot be read for one
// without the topic.
func TestARegistrationPlannedFromAnOlderRowTellsALostTopicsGap(t *testing.T) {
	t.Parallel()
	registration := func() string { return consumerRegistration(filterLostSession, "epoch-1", heldAdded, filterLostOther) }
	for _, row := range []struct {
		name  string
		first func(t *testing.T, r *filterLostRig)
	}{
		{"the registration is answered", func(*testing.T, *filterLostRig) {}},
		{"its client gives up before the row is stored", func(t *testing.T, r *filterLostRig) {
			waits, givesUp := context.WithCancel(testwait.Context(t))
			r.deps.consumers.afterRegisterFilter = givesUp
			r.mux.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(registration())).WithContext(waits))
			r.deps.consumers.afterRegisterFilter = nil
			if waits.Err() == nil {
				t.Fatal("the plant did not take: the registration ended before it set the consumer's filter")
			}
		}},
		{"the first read of the stored row fails", func(t *testing.T, r *filterLostRig) {
			var failed atomic.Bool
			swapRegistryInterestHandle(t, r.deps.registry, func(current bus.KeyValue) bus.KeyValue {
				return leaderReadsFail(current, func(key string) bool { return key == filterLostSession && failed.CompareAndSwap(false, true) })
			})
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newFilterLostRig(t, consumernames.ModeFixed, filterLostOther)
			r.deps.registry.StopWatch()
			elsewhere, err := store.Open(t.Context(), r.harness.client.Conn, store.WithReplicas(1))
			if err != nil {
				t.Fatalf("open another listener's registry: %v", err)
			}
			t.Cleanup(elsewhere.StopWatch)
			if _, err := elsewhere.Upsert(store.Interest{SessionID: filterLostSession}, []string{heldAdded}); err != nil {
				t.Fatalf("follow the topic at another listener: %v", err)
			}
			if copied, err := r.deps.registry.Get(testwait.Context(t), filterLostSession); err != nil || slices.Contains(copied.Topics, heldAdded) {
				t.Fatalf("the plant did not take: this listener's copy of the row is %+v (%v), want it without %s", copied, err, heldAdded)
			}
			r.losesTheTopic(t, filterLostDelivered)
			row.first(t, r)
			if answer := r.subscribe(t, registration()); answer.Delivery == nil || answer.Delivery.Gap == nil || !*answer.Delivery.Gap {
				t.Errorf("a message on the followed topic went by, and the registration was answered %s, want a gap", answer.raw)
			}
			if filters := r.filters(t, filterLostSession); !slices.Contains(filters, heldAdded) {
				t.Fatalf("the consumer follows %v, want the topic %s back", filters, heldAdded)
			}
			if r.hearsOfAGap(t, heldAddedMessage) {
				t.Error("the session heard of the same gap again")
			}
		})
	}
}

// A registration that finds a consumer which starts later than its session is owed asks for the consumer
// a second time. Another call can have made one meanwhile that starts early enough and lacks a topic, so
// only the second call finds that topic lost, and the session hears of that too. Control: judge by what
// the first call found.
func TestATopicThatOnlyARegistrationsSecondConsumerCallFindsLostTellsAGap(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	rig.deps.consumers.gaps = &gapNotices{delivery: rig.deps.consumers}
	ctx, name := testwait.Context(t), fixedConsumerName(t, filterLostSession)
	lost := rig.store(t, heldAddedMessage)
	rig.subscribe(t, consumerRegistration(filterLostSession, "epoch-1", heldAdded, filterLostOther))
	if start := rig.startSeq(t, filterLostSession); start <= lost {
		t.Fatalf("the plant did not take: the consumer starts at %d, want it past message %d on the topic", start, lost)
	}
	follows := rig.filters(t, filterLostSession)
	writes := func(filters []string) {
		if _, err := rig.consumers.UpdateFilter(ctx, filterLostSession, filters); err != nil {
			t.Fatalf("set the consumer's topics to %v: %v", filters, err)
		}
	}
	writes(sessionConsumerFilter(filterLostSession, []string{contracts.LegacyAgentSubject(filterLostSession), filterLostOther}))
	makeWithout := rig.anotherConsumerAt(t, filterLostSession, lost)
	writes(follows)
	promised := rig.entry(t, filterLostSession)
	promised.ConsumerStart = lost
	promised.MarkConsumerUnconfirmed()
	if err := rig.harness.sessions.Put(filterLostSession, promised); err != nil {
		t.Fatalf("promise the session the start %d: %v", lost, err)
	}

	consumers, reads := rig.deps.consumers.consumers, 0
	consumers.SetInfoFault(func(string) error {
		if reads++; reads != 2 {
			return nil
		}
		if err := rig.harness.client.JS().DeleteConsumer(bus.Stream, name); err != nil {
			t.Fatalf("delete the consumer that the first call found: %v", err)
		}
		makeWithout()
		answer, err := rig.harness.client.Connection().RequestWithContext(ctx, "$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+name, []byte(`{"batch":1,"expires":200000000}`))
		if err != nil || answer.Header.Get("Status") != "408" {
			t.Fatalf("the plant did not take: a short pull was answered %+v (%v), want the 408 that the server sends after it has looked for a message", answer, err)
		}
		return nil
	})
	answer := rig.subscribe(t, consumerRegistration(filterLostSession, "epoch-2", heldAdded, filterLostOther))
	consumers.SetInfoFault(nil)
	if start, filters := rig.startSeq(t, filterLostSession), rig.filters(t, filterLostSession); start != lost || !slices.Contains(filters, heldAdded) {
		t.Fatalf("after %d reads the consumer starts at %d and follows %v, want the one made at %d with the topic %s back", reads, start, filters, lost, heldAdded)
	}
	if answer.Delivery == nil || answer.Delivery.Gap == nil || !*answer.Delivery.Gap {
		t.Errorf("a message on the followed topic went by, and the registration was answered %s, want a gap", answer.raw)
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
