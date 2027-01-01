//go:build testhooks

package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestARestartCutOnItsKeptConsumerSkipsNoMessage(t *testing.T) {
	t.Parallel()
	const (
		firstAnswer  = "before the first update's answer"
		betweenBoth  = "between the two updates"
		secondAnswer = "before the second update's answer"
	)
	for i, row := range []struct {
		cut     string
		resumed bool
	}{
		{firstAnswer, false}, {firstAnswer, true},
		{betweenBoth, false}, {betweenBoth, true},
		{secondAnswer, false}, {secondAnswer, true},
	} {
		t.Run(fmt.Sprintf("%s, the next registration has a resume point %t", row.cut, row.resumed), func(t *testing.T) {
			t.Parallel()
			owner, following := sessionConsumersOnStream(t)
			hold := testnats.StartReplyHold(t, testnats.URL(t))
			ending, err := ConnectSessionConsumers([]string{hold.URL()}, 0, nil, answered(t, WithReconnectWait(cutReconnectWait))...)
			if err != nil {
				t.Fatalf("connect the listener that ends: %v", err)
			}
			t.Cleanup(ending.Close)
			ending.ackWait = following.ackWait
			ctx := testwait.Context(t)
			session, topic := fmt.Sprintf("ses_cut_kept_%d", i), "notifications.github.o.r.push"
			filters := []string{contracts.LegacyAgentSubject(session), topic}
			if _, err := ending.Ensure(ctx, session, filters, 0); err != nil {
				t.Fatalf("ensure: %v", err)
			}
			unseen := publishStored(t, owner, topic, "unseen")
			pull := pullSession(t, ending, session)
			requireNext(t, pull, unseen, "the message the session never sees")
			pull.Stop()
			waitForAckPending(t, ending, session, 1)

			cutAtTheAnswer := func() {
				update := hold.Hold(consumerAPI("CREATE", fixedName(t, session)))
				go func() {
					select {
					case <-update.Withheld():
						hold.Cut()
					case <-ctx.Done():
					}
				}()
			}
			left := requeueAckWait
			switch row.cut {
			case firstAnswer:
				cutAtTheAnswer()
			case betweenBoth:
				ending.SetRequeueHold(func(context.Context) error { hold.Cut(); return nil })
			case secondAnswer:
				left = following.ackWait
				ending.SetRequeueHold(func(context.Context) error { cutAtTheAnswer(); return nil })
			}
			if start, err := ending.RestartAtFloor(ctx, session, filters); err == nil {
				t.Fatalf("control: the restart cut %s = %+v, want an error", row.cut, start)
			}
			ending.Close()
			requireAckWait(t, following, session, left)

			asked := uint64(0)
			if row.resumed {
				asked = unseen + 1
			}
			if _, err := following.Ensure(ctx, session, filters, asked); err != nil {
				t.Fatalf("the registration at the next listener: %v", err)
			}
			later := publishStored(t, owner, topic, "later")
			if _, err := following.RestartAtFloor(ctx, session, filters); err != nil {
				t.Fatalf("the next listener's restart: %v", err)
			}
			requireAckWait(t, following, session, following.ackWait)
			again := pullSession(t, following, session)
			for _, seq := range []uint64{unseen, later} {
				requireNext(t, again, seq, "the next listener delivers what the session never saw, then the new message")
			}
		})
	}
}

// A consumer that is gone has no floor to read again, so the start is saved before the record's
// write can fail. Control: a start saved after that write, which leaves the next restart none.
func TestARestartWhoseConsumerIsGoneKeepsItsStartWhenItsRecordCannotBeWritten(t *testing.T) {
	t.Parallel()
	const session = "ses_restart_gone_unrecorded"
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	filters := []string{contracts.LegacyAgentSubject(session)}
	if _, err := consumers.Ensure(ctx, session, filters, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	done := publishStored(t, owner, filters[0], "done")
	pull := pullSession(t, consumers, session)
	if err := next(t, pull).Ack(); err != nil {
		t.Fatalf("ack: %v", err)
	}
	pull.Stop()
	waitForAckFloor(t, consumers, session, done)
	held := holdOneUnderAWaitingPull(t, owner, consumers, session, filters[0])
	consumers.SetRequeueHold(func(context.Context) error {
		return owner.JS().DeleteConsumer(Stream, fixedName(t, session))
	})
	unwritten := errors.New("the resume record was not written")
	setRecordFault(consumers, func(string) error { return unwritten })
	if start, err := consumers.RestartAtFloor(ctx, session, filters); !errors.Is(err, unwritten) {
		t.Fatalf("UNKNOWN: RestartAtFloor of a consumer removed under it, whose record cannot be written = %+v, %v; want that failure", start, err)
	}
	setRecordFault(consumers, nil)
	consumers.SetRequeueHold(nil)

	start, err := consumers.RestartAtFloor(ctx, session, filters)
	if err != nil || !start.Created || start.StartSeq != held {
		t.Fatalf("the next RestartAtFloor = %+v, %v; want the consumer created at the unconfirmed message %d", start, err, held)
	}
	requireNext(t, pullSession(t, consumers, session), held, "the unconfirmed message, which the removed consumer still owed")
}

func TestARestartWhoseConsumerWentWithItsStreamSkipsNoMessageOfTheNewOne(t *testing.T) {
	t.Parallel()
	const newStream = "the-stream-made-again"
	unwritten := errors.New("the resume record was not written")
	bystander := func(t *testing.T, owner *Client, _ string) {
		publishStored(t, owner, contracts.LegacyAgentSubject("ses_restart_bystander"), "the new stream grows to the old start")
	}
	another := func(t *testing.T, owner *Client, session string) {
		record, err := json.Marshal(SessionResumeRecord{StreamID: newStream})
		if err != nil {
			t.Fatal(err)
		}
		publishStored(t, owner, SessionResumeSubject(session), string(record))
	}
	nothing := func(*testing.T, *Client, string) {}
	for i, row := range []struct {
		name  string
		same  bool
		grown bool
		fails error
		write func(t *testing.T, owner *Client, session string)
	}{
		{"its record cannot be written", false, false, unwritten, bystander},
		{"another writer's record comes first", false, false, nil, another},
		{"the new stream has grown and its record cannot be written", false, true, unwritten, nothing},
		{"the new stream has grown and another writer's record comes first", false, true, nil, another},
		{"the new stream has grown and its record is written", false, true, nil, nothing},
		{"the new stream has the old identity and its record cannot be written", true, false, unwritten, bystander},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			session := fmt.Sprintf("ses_restart_gone_with_its_stream_%d", i)
			owner, consumers := sessionConsumersOnStream(t)
			ctx := testwait.Context(t)
			filters := []string{contracts.LegacyAgentSubject(session)}
			if _, err := consumers.Ensure(ctx, session, filters, 0); err != nil {
				t.Fatalf("ensure: %v", err)
			}
			publishStored(t, owner, filters[0], "done")
			done := publishStored(t, owner, filters[0], "done too")
			pull := pullSession(t, consumers, session)
			for range 2 {
				if err := next(t, pull).Ack(); err != nil {
					t.Fatalf("ack: %v", err)
				}
			}
			pull.Stop()
			waitForAckFloor(t, consumers, session, done)
			held := holdOneUnderAWaitingPull(t, owner, consumers, session, filters[0])
			var unseen uint64
			consumers.SetRequeueHold(func(context.Context) error {
				info, err := owner.JS().StreamInfo(Stream)
				if err != nil {
					return err
				}
				if !row.same {
					info.Config.Metadata = map[string]string{StreamIDMetadataKey: newStream}
				}
				if err := owner.JS().DeleteStream(Stream); err != nil {
					return err
				}
				if _, err := owner.JS().AddStream(&info.Config); err != nil {
					return err
				}
				unseen = publishStored(t, owner, filters[0], "unseen")
				if row.grown {
					bystander(t, owner, session)
				}
				return nil
			})
			setRecordFault(consumers, func(string) error { row.write(t, owner, session); return row.fails })
			start, err := consumers.RestartAtFloor(ctx, session, filters)
			if !errors.Is(err, row.fails) || unseen == 0 {
				t.Fatalf("UNKNOWN: RestartAtFloor whose stream was made again, with a message at %d = %+v, %v; want %v", unseen, start, err, row.fails)
			}
			setRecordFault(consumers, nil)
			consumers.SetRequeueHold(nil)
			if row.fails != nil {
				start, err = consumers.RestartAtFloor(ctx, session, filters)
			}
			if err != nil || !start.Created || start.StartSeq != unseen {
				t.Fatalf("the restart after the finding = %+v, %v; want the consumer created at %d, the new stream's first message, and not at %d, which the session held on the old stream", start, err, unseen, held)
			}
			requireNext(t, pullSession(t, consumers, session), unseen, "the new stream's first message, which the session never saw")
		})
	}
}

// The failed restart still reports the consumer that it read, which nothing else keeps once the
// consumer is gone. Control: a step that is taken after the record's write.
func TestARestartWhoseConsumerIsGoneReportsItWhenItsRecordCannotBeWritten(t *testing.T) {
	t.Parallel()
	const session = "ses_restart_gone_reported"
	owner, consumers, filters, _ := heldRestartSession(t, session)
	gone := consumerInfo(t, consumers, session)
	consumers.SetRequeueHold(func(context.Context) error { return owner.JS().DeleteConsumer(Stream, gone.Name) })
	unwritten := errors.New("the resume record was not written")
	setRecordFault(consumers, func(string) error { return unwritten })
	failed, err := consumers.RestartAtFloor(testwait.Context(t), session, filters)
	if !errors.Is(err, unwritten) {
		t.Fatalf("UNKNOWN: RestartAtFloor of a consumer removed under it, whose record cannot be written = %+v, %v; want that failure", failed, err)
	}
	last := failed.Steps[len(failed.Steps)-1]
	if last.Kind != ConsumerMissing || last.Open || !last.Prior.PriorCreated.Equal(gone.Created) || last.Prior.PriorSent != 1 {
		t.Fatalf("the failed restart's last step = %+v, want the consumer created at %s missing, with one message handed out and no start kept before", last, gone.Created)
	}
}

// Another listener can make the session's consumer while a restart finds it gone. The restart makes
// its own from the message the session has not confirmed, so none is lost where the other consumer
// starts later. No start stays behind, so a session that comes back from the other listener gets no
// confirmed message again. Control: a restart that saves its start and leaves the other consumer.
func TestARestartWhoseConsumerIsGoneMakesItsOwnOverAnotherListeners(t *testing.T) {
	t.Parallel()
	for _, refuses := range []bool{false, true} {
		for _, returns := range []bool{false, true} {
			t.Run(fmt.Sprintf("the other consumer refuses the second update %t, the session comes back from the other listener %t", refuses, returns), func(t *testing.T) {
				t.Parallel()
				owner, here := sessionConsumersOnStream(t)
				there, err := ConnectSessionConsumers([]string{testnats.URL(t)}, 0, nil, answered(t)...)
				if err != nil {
					t.Fatalf("connect the other listener: %v", err)
				}
				t.Cleanup(there.Close)
				there.ackWait = here.ackWait
				ctx, session := testwait.Context(t), fmt.Sprintf("ses_restart_over_another_%t_%t", refuses, returns)
				filters := []string{contracts.LegacyAgentSubject(session)}
				before, err := here.Ensure(ctx, session, filters, 0)
				if err != nil {
					t.Fatalf("ensure: %v", err)
				}
				done := publishStored(t, owner, filters[0], "done")
				pull := pullSession(t, here, session)
				if err := next(t, pull).Ack(); err != nil {
					t.Fatalf("ack: %v", err)
				}
				pull.Stop()
				waitForAckFloor(t, here, session, done)
				held := holdOneUnderAWaitingPull(t, owner, here, session, filters[0])
				from := before.StartSeq
				if refuses {
					from = held + 1
				}
				name := fixedName(t, session)
				here.SetRequeueFault(func() bool {
					if err := owner.JS().DeleteConsumer(Stream, name); err != nil {
						t.Errorf("delete the session's consumer: %v", err)
					}
					return false
				})
				here.SetRequeueHold(func(ctx context.Context) error {
					if made, err := there.Ensure(ctx, session, filters, from); err != nil || !made.Created || made.StartSeq != from {
						t.Errorf("the plant did not take: the other listener's create = %+v, %v, want one from %d", made, err, from)
					}
					if returns {
						here.SetInfoFault(func(string) error { return errors.New("the other listener's consumer was not read") })
					}
					return nil
				})
				start, err := here.RestartAtFloor(ctx, session, filters)
				here.SetRequeueFault(nil)
				here.SetRequeueHold(nil)
				here.SetInfoFault(nil)
				if !returns {
					if err != nil {
						start, err = here.RestartAtFloor(ctx, session, filters)
					}
					if err != nil {
						t.Fatalf("the restart = %+v, %v", start, err)
					}
					requireNext(t, pullSession(t, here, session), held, "the message the session has not confirmed")
					return
				}
				if _, err := there.Ensure(ctx, session, filters, 0); err != nil {
					t.Fatalf("register at the other listener: %v", err)
				}
				last := publishStored(t, owner, filters[0], "confirmed at the other listener")
				moved := pullSession(t, there, session)
				for seq := uint64(0); seq != last; {
					msg := next(t, moved)
					if err := msg.Ack(); err != nil {
						t.Fatalf("ack at the other listener: %v", err)
					}
					seq = msg.StreamSeq
				}
				waitForAckFloor(t, there, session, last)
				moved.Stop()
				if gone, err := there.Delete(ctx, session, nil); err != nil || gone.Floor != last {
					t.Fatalf("deregister at the other listener = %+v, %v; want floor %d", gone, err, last)
				}
				fresh := publishStored(t, owner, filters[0], "new")
				if _, err := here.Ensure(ctx, session, filters, 0); err != nil {
					t.Fatalf("register at the first listener again: %v", err)
				}
				requireNext(t, pullSession(t, here, session), fresh, "the first message the session has not confirmed at either listener")
			})
		}
	}
}

// Another listener can act on the session's consumer up to the restart's last read of it, right before
// the delete. The new consumer then starts after what that read finds confirmed. Where the restart adds
// a topic it starts after the floor of the first read, since the old consumer passes over that topic's
// messages, and its floor with them. The same holds after the answer to its update, where that describes
// a consumer that the other listener made with one topic more: the update took the topic away. Where the
// session got another consumer after that, the restart goes by that one, and deletes nothing if it could
// not read it. Controls: a restart that starts after the first read's floor in each case, one that always
// takes the last read's, one that deletes a consumer it did not read first, and one that deletes though
// its last read was refused.
func TestARestartGoesByItsLastReadBeforeItsDelete(t *testing.T) {
	t.Parallel()
	const topic = "notifications.github.o.r.push"
	refused := errors.New("the consumer was not read")
	for i, row := range []struct {
		name                        string
		adds, adopts, again, refuse bool
	}{
		{name: "the other listener confirms the held message"},
		{name: "it confirms that and a later one, and the restart adds a topic", adds: true},
		{name: "it makes the consumer again with one topic more before the answer to the update, and confirms more after it", adopts: true},
		{name: "it makes the consumer again and confirms more there", again: true},
		{name: "it makes the consumer again, and the read is refused", again: true, refuse: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			owner, here := sessionConsumersOnStream(t)
			there, err := ConnectSessionConsumers([]string{testnats.URL(t)}, 0, nil, answered(t)...)
			if err != nil {
				t.Fatalf("connect the other listener: %v", err)
			}
			t.Cleanup(there.Close)
			here.ackWait, there.ackWait = pastTheDeadline(t), pastTheDeadline(t)
			ctx, session := testwait.Context(t), fmt.Sprintf("ses_last_read_%d", i)
			own := contracts.LegacyAgentSubject(session)
			followed, asked := []string{own, topic}, []string{own}
			switch {
			case row.adds:
				followed, asked = asked, followed
			case row.adopts:
				followed = asked
			}
			before, err := there.Ensure(ctx, session, slices.Clone(followed), 0)
			if err != nil {
				t.Fatalf("ensure: %v", err)
			}
			publishStored(t, owner, contracts.LegacyAgentSubject(session+"_bystander"), "so that the floor is above 0")
			confirms := func(msg SessionMessage) {
				if err := msg.Ack(); err != nil {
					t.Fatalf("confirm the message stored at %d: %v", msg.StreamSeq, err)
				}
			}
			confirmed, held := publishStored(t, owner, own, "confirmed"), publishStored(t, owner, own, "held")
			pull := pullSession(t, there, session)
			confirms(requireNext(t, pull, confirmed, "the message confirmed before the restart"))
			holds := requireNext(t, pull, held, "the message the restart finds awaiting an ack")
			pull.Stop()
			waitForAckFloor(t, there, session, confirmed)
			waitForAckPending(t, there, session, 1)

			var standing time.Time
			var want, passed uint64
			returns := func(filters ...string) *SessionPull {
				if _, err := there.Delete(ctx, session, nil); err != nil {
					t.Fatalf("stop the session at the other listener: %v", err)
				}
				returned, err := there.Ensure(ctx, session, filters, confirmed)
				if err != nil || !returned.Created {
					t.Fatalf("the session's return at the other listener = %+v, %v; want a new consumer", returned, err)
				}
				standing, want = returned.CreatedAt, held+1
				pull := pullSession(t, there, session)
				confirms(requireNext(t, pull, confirmed, "the message that the session asked for again"))
				confirms(requireNext(t, pull, held, "the message confirmed on the new consumer"))
				waitForAckFloor(t, there, session, held)
				return pull
			}
			var open *SessionPull
			if row.adopts {
				here.SetRequeueHold(func(context.Context) error {
					here.SetRequeueHold(nil)
					open = returns(own, topic)
					waitUntil(t, "a pull request to wait on the new consumer", func() (bool, string) {
						waiting := consumerInfo(t, there, session).NumWaiting
						return waiting > 0, fmt.Sprintf("%d wait", waiting)
					})
					return nil
				})
			}
			acted := false
			acts := func() {
				acted = true
				switch {
				case row.adopts:
					passed = publishStored(t, owner, topic, "on the topic that the restart's update took away")
					later := publishStored(t, owner, own, "later")
					confirms(requireNext(t, open, later, "the message after the one that the consumer passes over"))
					open.Stop()
					waitForAckFloor(t, there, session, later)
				case row.again:
					pull := returns(followed...)
					requireNext(t, pull, publishStored(t, owner, own, "later"), "the message held on the new consumer")
					pull.Stop()
					waitForAckPending(t, there, session, 1)
				case row.adds:
					passed = publishStored(t, owner, topic, "on the added topic")
					later := publishStored(t, owner, own, "later")
					pull := pullSession(t, there, session)
					confirms(requireNext(t, pull, later, "the message after the one that the consumer passes over"))
					confirms(holds)
					pull.Stop()
					waitForAckFloor(t, there, session, later)
					standing, want = before.CreatedAt, confirmed+1
				default:
					confirms(holds)
					waitForAckFloor(t, there, session, held)
					standing, want = before.CreatedAt, held+1
				}
			}
			here.SetRecordFault(func(string) error {
				here.SetRecordFault(nil)
				here.SetInfoFault(func(string) error {
					here.SetInfoFault(nil)
					acts()
					if row.refuse {
						return refused
					}
					return nil
				})
				return nil
			})
			start, err := here.RestartAtFloor(ctx, session, asked)
			if !acted || row.adopts && passed < want {
				t.Fatalf("the plant did not take: the restart = %+v, %v, with no read of the consumer after its resume record", start, err)
			}
			if row.refuse {
				if stands := consumerInfo(t, there, session).Created; !errors.Is(err, refused) || !stands.Equal(standing) {
					t.Errorf("the restart whose last read is refused = %+v, %v, and the consumer of %s stands; want that failure and the one of %s", start, err, stands, standing)
				}
				return
			}
			if err != nil || !start.Created || start.StartSeq != want || !start.PriorCreated.Equal(standing) {
				t.Fatalf("the restart = %+v, %v; want a new consumer that starts at %d, after the one of %s", start, err, want, standing)
			}
			if row.adds {
				pull := pullSession(t, here, session)
				requireNext(t, pull, held, "the first message after the first read's floor")
				requireNext(t, pull, passed, "the message on the added topic, which the old consumer passed over")
			}
		})
	}
}
