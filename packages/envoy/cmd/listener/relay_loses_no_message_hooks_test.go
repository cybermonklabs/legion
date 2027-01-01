//go:build testhooks

package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const toldSession = "ses_loses_none_untold"

// A session gets each message that it has not confirmed, or is told that messages may be missing,
// whatever happens to its stream, its consumer or its topics while its relay restarts the consumer.
func TestARestartOrAFilterChangeLosesNoMessageUntold(t *testing.T) {
	t.Parallel()
	for _, mode := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		t.Run(fmt.Sprintf("%s names, the stream is made again before the create reaches the server", mode), func(t *testing.T) {
			t.Parallel()
			r := newReplacedStreamRig(t, mode)
			confirmed := r.confirms(t, 2)
			r.holds(t)
			release := r.restartsUpToItsCreate(t)
			recreateStream(t, r.harness.client, false)
			sent := map[string]uint64{}
			for range confirmed + 1 {
				item, seq := storeAs(t, r.relayRig, toldSession, "done-")
				sent[item.EventID] = seq
			}
			release()
			r.requireEachOrTold(t, sent)
		})
		t.Run(fmt.Sprintf("%s names, the stream is made again before the create, and the read after it is refused", mode), func(t *testing.T) {
			t.Parallel()
			r := newReplacedStreamRig(t, mode)
			confirmed := r.confirms(t, 2)
			r.holds(t)
			above, aboveSeq := storeAs(t, r.relayRig, toldSession, "done-")
			r.standIn.next(t, above)
			awaitAckState(t, r.consumers, toldSession, 1, confirmed)
			awaitCounts(t, r.met, outcomeCounts{outcomeSeries(outcomeDone): 3})
			release := r.restartsUpToItsCreate(t)
			recreateStream(t, r.harness.client, false)
			for range aboveSeq - 1 {
				r.storeEvent(t, contracts.LegacyAgentSubject("ses_another"))
			}
			item, seq := storeAs(t, r.relayRig, toldSession, "done-")
			if seq != aboveSeq {
				t.Fatalf("the plant did not take: the new stream holds the session's message at %d, want %d, where the old stream held a confirmed one", seq, aboveSeq)
			}
			remade, err := r.harness.client.StreamID(testwait.Context(t))
			if err != nil {
				t.Fatal(err)
			}
			before := seriesValue(t, r.met, outcomeSeries(outcomeRedelivered))
			r.reads.pass(`"subjects_filter"`)
			r.reads.stallFirst(1, "$JS.API.STREAM.INFO."+bus.Stream)
			release()
			read := testwait.Next(t, "the read of the stream after the create", &r.reads.dropped, func(sent droppedRequest) bool {
				return strings.HasPrefix(sent.subject, "$JS.API.STREAM.INFO."+bus.Stream)
			})
			answerDropped(t, r.admin, read, leaderlessStreamAnswer)
			frame := r.standIn.next(t, item)
			awaitAcked(t, r.consumers, toldSession, seq)
			if got := frame.msg.Header.Get(bus.RelayHeaderStreamID); got != remade {
				t.Errorf("the frame of message %d names stream %s, want %s, the stream that holds the message", seq, got, remade)
			}
			if wrong := (outcomeCounts{outcomeSeries(outcomeDone): 4, outcomeSeries(outcomeRedelivered): before}).mismatches(t, r.met); wrong != "" {
				t.Errorf("after the session confirmed message %d of the new stream: %s", seq, wrong)
			}
		})
	}
	t.Run("fixed names, another process makes the consumer from a later start while its message waits", func(t *testing.T) {
		t.Parallel()
		r := newRestartRig(t, consumernames.ModeFixed)
		held, before, consumers := r.leavesMessage(t), r.info(t), r.deps.consumers.consumers
		consumers.SetRequeueHold(func(context.Context) error {
			consumers.SetRequeueHold(nil)
			r.madeAgainElsewhere(t, held+1-before.Config.OptStartSeq)
			return nil
		})
		failed := r.restart(t)
		if failed.pull != nil {
			t.Fatalf("the plant did not take: the restart = %+v, want no pull", failed)
		}
		r.requireEachOrToldAt(t, map[string]uint64{"held": held}, failed.start.Gap)
	})
	for _, row := range []struct {
		name                   string
		registers, noResponder bool
	}{
		{name: "and the relay restarts again at once"},
		{name: "and the session registers before the relay restarts again", registers: true},
		{name: "since no server took it, and the relay restarts again at once", noResponder: true},
	} {
		t.Run("fixed names, a topic is followed while a delete gets no answer, "+row.name, func(t *testing.T) {
			t.Parallel()
			r := newRestartRig(t, consumernames.ModeFixed)
			held, before, consumers, other := r.leavesMessage(t), r.info(t), r.deps.consumers.consumers, r.otherProcess(t, consumernames.ModeFixed)
			sent, filters := map[string]uint64{"held": held}, append(slices.Clone(before.Config.FilterSubjects), heldAdded)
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
			stores := func() {
				ack, err := r.harness.client.JS().Publish(heldAddedMessage, marshalListenerEnvelope(t, listenerTestEnvelope(heldAddedMessage, "added-"+id.New())))
				if err != nil {
					t.Fatalf("store a message on the topic that was added: %v", err)
				}
				sent["on the added topic"] = ack.Sequence
				_, sent["of the session"] = storeAs(t, r.relayRig, landedCreateSession, "later-")
				takesTo(sent["of the session"])
				open.Stop()
			}
			consumers.SetRequeueHold(func(context.Context) error {
				consumers.SetRequeueHold(nil)
				r.follows(t, heldAdded)
				if start, err := other.Ensure(testwait.Context(t), landedCreateSession, filters, 0); err != nil || !slices.Contains(r.info(t).Config.FilterSubjects, heldAdded) {
					t.Fatalf("the plant did not take: the registration at the other process = %+v, %v, and the consumer follows %v", start, err, r.info(t).Config.FilterSubjects)
				}
				var err error
				if open, err = other.Pull(testwait.Context(t), landedCreateSession, before.Name, bus.PullRequeued(bus.SessionConsumerMaxAckPending)); err != nil {
					t.Fatalf("pull on another process's behalf: %v", err)
				}
				t.Cleanup(open.Stop)
				takesTo(held)
				r.requests(t, true)
				return nil
			})
			var failed landedRestart
			if row.noResponder {
				consumers.SetDeleteSendFault(func(string) error {
					consumers.SetDeleteSendFault(nil)
					stores()
					return natsgo.ErrNoResponders
				})
				failed = r.restart(t)
			} else {
				failed = r.restartWithheld(t, r.stall, "$JS.API.CONSUMER.DELETE."+bus.Stream, func() []byte {
					stores()
					r.fake.Set(r.fake.Now().Add(relayRestartCallBudget()))
					return nil
				})
			}
			stands := r.info(t)
			t.Logf("the restart whose delete got no answer ended with outcome %v; the same consumer stands: %t; it follows the added topic: %t", failed.outcome, stands.Created.Equal(before.Created), slices.Contains(stands.Config.FilterSubjects, heldAdded))
			if failed.pull != nil || len(sent) != 3 || !stands.Created.Equal(before.Created) {
				t.Fatalf("the plant did not take: the restart = %+v after the messages %v, want no pull and the old consumer", failed, sent)
			}
			told := false
			if row.registers {
				answer := r.subscribe(t, consumerRegistration(landedCreateSession, "epoch-1", heldAdded))
				told = answer.Delivery != nil && answer.Delivery.Gap != nil && *answer.Delivery.Gap
				stands = r.info(t)
				t.Logf("the registration told a gap: %t; the same consumer stands: %t; it follows the added topic: %t", told, stands.Created.Equal(before.Created), slices.Contains(stands.Config.FilterSubjects, heldAdded))
			}
			r.requireEachOrToldAt(t, sent, told)
		})
	}
}

type replacedStreamRig struct {
	*outcomeRig
	reads   *subjectStallRelay
	admin   *natsgo.Conn
	standIn *sessionStandIn
}

func newReplacedStreamRig(t *testing.T, mode consumernames.Mode) *replacedStreamRig {
	t.Helper()
	url := testnats.URL(t)
	r := &replacedStreamRig{admin: testnats.Connect(t, url), reads: startSubjectStallRelay(t, url)}
	if mode == consumernames.ModeFresh {
		if _, err := consumernames.CreateSessionBucket(testwait.Context(t), r.admin, bus.ConnRequester{Conn: r.admin}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}); err != nil {
			t.Fatalf("create the selection bucket: %v", err)
		}
	}
	named := []bus.ConnectOption{bus.WithConsumerNames(mode)}
	consumers := newSessionConsumerRigWithConnections(t, relayRigClient(t, r.reads.relayed, named...), url, url, named, nil)
	r.outcomeRig = outcomeRigOver(relayRigOver(t, consumers, url, relayPauseFirst, relayPauseMax, nil))
	r.deps.consumers.consumerCounts = newSessionConsumerCounts(r.met)
	r.relays.setOwned(true)
	r.standIn = startSessionStandIn(t, url, toldSession, answerByPrefix)
	r.register(t, toldSession)
	r.awaitStarted(t, toldSession)
	return r
}

func (r *replacedStreamRig) confirms(t *testing.T, n int) (last uint64) {
	t.Helper()
	for range n {
		item, seq := storeAs(t, r.relayRig, toldSession, "done-")
		r.standIn.next(t, item)
		last = seq
	}
	awaitAcked(t, r.consumers, toldSession, last)
	return last
}

func (r *replacedStreamRig) holds(t *testing.T) {
	t.Helper()
	item, _ := storeAs(t, r.relayRig, toldSession, "held-")
	r.standIn.next(t, item)
}

func (r *replacedStreamRig) restartsUpToItsCreate(t *testing.T) (release func()) {
	t.Helper()
	stands, err := r.consumers.Info(testwait.Context(t), toldSession)
	if err != nil {
		t.Fatalf("read the session's consumer: %v", err)
	}
	creating, hold, release := detachedGate(t)
	consumers := r.deps.consumers.consumers
	consumers.SetCreateFault(func(string) error { hold(); return nil })
	t.Cleanup(func() { consumers.SetCreateFault(nil) })
	leavePullWaitingOn(t, r.admin, stands.Name)
	if answer := r.subscribe(t, consumerRegistration(toldSession, "epoch-2")); answer.Delivery == nil || answer.Delivery.Gap != nil && *answer.Delivery.Gap {
		t.Fatalf("the plant did not take: the registration that restarts the relay answered %s, want no gap", answer.raw)
	}
	testwait.Receive(t, "the restart to reach its create", creating)
	return release
}

func (r *replacedStreamRig) requireEachOrTold(t *testing.T, sent map[string]uint64) {
	t.Helper()
	last, lastSeq := storeAs(t, r.relayRig, toldSession, "done-")
	came, told := map[string]bool{}, false
	var frames []relayedFrame
	for !came[last.EventID] {
		frame := r.standIn.receive(t, 1)[0]
		frames = append(frames, frame)
		came[frame.item.EventID], told = true, told || frame.msg.Header.Get(bus.RelayHeaderGap) == "true"
	}
	var lost []uint64
	for eventID, seq := range sent {
		if !came[eventID] {
			lost = append(lost, seq)
		}
	}
	slices.Sort(lost)
	t.Logf("of the new stream's messages up to %d the session got %v; told of a gap: %t", lastSeq, frameEvents(frames), told)
	if len(lost) > 0 && !told {
		t.Errorf("the session never got messages %v, and no frame and no registration told it of a gap", lost)
	}
}

func (r *restartRig) requireEachOrToldAt(t *testing.T, sent map[string]uint64, told bool) {
	t.Helper()
	next := r.restart(t)
	if next.pull == nil {
		t.Fatalf("the restart after the failed one = %+v, want a pull", next)
	}
	_, last := storeAs(t, r.relayRig, landedCreateSession, "last-")
	came := map[uint64]bool{}
	for !came[last] {
		msg, err := next.pull.Next(testwait.Context(t))
		if err != nil {
			t.Fatalf("take the messages up to %d: %v; of %v came %v", last, err, sent, came)
		}
		came[msg.StreamSeq] = true
	}
	told = told || next.start.Gap
	var lost []string
	for name, seq := range sent {
		if !came[seq] {
			lost = append(lost, fmt.Sprintf("%s (%d)", name, seq))
		}
	}
	slices.Sort(lost)
	t.Logf("the next restart made the consumer: %t, from %d; of %v and the last message %d came %v; told of a gap: %t", next.start.Created, next.start.StartSeq, sent, last, came, told)
	if len(lost) > 0 && !told {
		t.Errorf("the session never got the messages %v, and no restart told it of a gap", lost)
	}
}
