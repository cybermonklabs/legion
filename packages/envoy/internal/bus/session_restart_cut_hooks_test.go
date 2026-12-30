//go:build testhooks

package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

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

// A restart whose consumer is gone at its first update saves that consumer's start, also where its
// second update is answered with another process's consumer or gets no answer. The start holds for
// the stream it was read from alone: on a stream made again, whichever call uses it begins at the
// first message. Controls: a start that names no stream, and one whose stream goes with the log line
// it owes, skip the new stream's first message.
func TestAStartSavedForALostConsumerSkipsNoMessageOfAStreamMadeAgain(t *testing.T) {
	t.Parallel()
	const (
		sameRestart    = "the same restart"
		nextRestart    = "the next restart"
		laterRestart   = "the restart after one whose create failed"
		registration   = "a registration"
		deregistration = "a registration after a deregistration"
	)
	for i, row := range []struct {
		unanswered bool
		uses       string
		stays      bool
	}{
		{false, sameRestart, false},
		{false, nextRestart, false},
		{false, registration, false},
		{false, deregistration, false},
		{true, nextRestart, false},
		{true, laterRestart, false},
		{true, registration, false},
		{true, deregistration, false},
		{false, sameRestart, true},
		{true, nextRestart, true},
		{true, registration, true},
	} {
		t.Run(fmt.Sprintf("the second update is unanswered %t, %s uses the start, the stream stays %t", row.unanswered, row.uses, row.stays), func(t *testing.T) {
			t.Parallel()
			owner, other := sessionConsumersOnStream(t)
			hold := testnats.StartReplyHold(t, testnats.URL(t))
			consumers, err := ConnectSessionConsumers([]string{hold.URL()}, 0, nil, answered(t, WithReconnectWait(cutReconnectWait))...)
			if err != nil {
				t.Fatalf("connect the listener: %v", err)
			}
			t.Cleanup(consumers.Close)
			consumers.ackWait = other.ackWait
			ctx, session := testwait.Context(t), fmt.Sprintf("ses_restart_saved_start_%d", i)
			filters := []string{contracts.LegacyAgentSubject(session)}
			bystander := contracts.LegacyAgentSubject(session + "_bystander")
			publishStored(t, owner, bystander, "so that the session's consumer starts above 1")
			if _, err := consumers.Ensure(ctx, session, filters, 0); err != nil {
				t.Fatalf("ensure: %v", err)
			}
			want := holdOneUnderAWaitingPull(t, owner, consumers, session, filters[0])
			gone := consumerInfo(t, consumers, session)
			if start := ackFloor(gone) + 1; start != want || start < 2 {
				t.Fatalf("the plant did not take: the lost consumer's start is %d, want the held message's %d, above 1", start, want)
			}
			goes := func() error {
				if row.stays {
					if row.unanswered {
						return nil
					}
					return owner.JS().DeleteConsumer(Stream, gone.Name)
				}
				stream, err := owner.JS().StreamInfo(Stream)
				if err != nil {
					return err
				}
				stream.Config.Metadata = map[string]string{StreamIDMetadataKey: "the-stream-made-again"}
				if err := owner.JS().DeleteStream(Stream); err != nil {
					return err
				}
				if _, err := owner.JS().AddStream(&stream.Config); err != nil {
					return err
				}
				want = publishStored(t, owner, filters[0], "unseen")
				publishStored(t, owner, bystander, "the new stream grows to the old start")
				return nil
			}
			unread := errors.New("the other process's consumer was not read")
			reads := 0
			consumers.SetRequeueFault(func() bool {
				if err := owner.JS().DeleteConsumer(Stream, gone.Name); err != nil {
					t.Errorf("delete the session's consumer: %v", err)
				}
				return false
			})
			consumers.SetRequeueHold(func(ctx context.Context) error {
				if row.unanswered {
					hold.Cut()
					return nil
				}
				if _, err := other.upsert(ctx, gone.Name, gone.Config, "create"); err != nil {
					t.Errorf("make the other process's consumer: %v", err)
				}
				consumers.SetInfoFault(func(string) error {
					consumers.SetInfoFault(nil)
					if reads++; row.uses != sameRestart {
						return unread
					}
					return goes()
				})
				return nil
			})
			start, err := consumers.RestartAtFloor(ctx, session, filters)
			consumers.SetRequeueFault(nil)
			consumers.SetRequeueHold(nil)
			if row.uses != sameRestart {
				if err == nil || row.unanswered == errors.Is(err, unread) {
					t.Fatalf("the plant did not take: the first restart = %+v, %v; want a failure at the second update: %t", start, err, row.unanswered)
				}
				if row.unanswered {
					hold.Restore()
					testwait.Until(t, "the listener to reconnect", func() (string, bool) {
						conn := consumers.client.Connection()
						return conn.Status().String(), conn.IsConnected()
					})
				}
				if row.uses == laterRestart {
					consumers.SetCreateFault(func(string) error { return errors.New("the create failed") })
					if start, err := consumers.RestartAtFloor(ctx, session, filters); err == nil {
						t.Fatalf("the plant did not take: the restart whose create fails = %+v", start)
					}
					consumers.SetCreateFault(nil)
				}
				if err := goes(); err != nil {
					t.Fatalf("take the consumer or its stream away: %v", err)
				}
				switch row.uses {
				case deregistration:
					if _, err := consumers.Delete(ctx, session, nil); err != nil {
						t.Fatalf("deregister: %v", err)
					}
					start, err = consumers.Ensure(ctx, session, filters, 0)
				case registration:
					start, err = consumers.Ensure(ctx, session, filters, 0)
				default:
					start, err = consumers.RestartAtFloor(ctx, session, filters)
				}
			} else if reads != 1 {
				t.Fatalf("the plant did not take: the restart read the other process's consumer %d times, want once", reads)
			}
			if err != nil || !start.Created || start.StartSeq != want {
				t.Fatalf("%s = %+v, %v; want the consumer created at %d", row.uses, start, err, want)
			}
			requireNext(t, pullSession(t, consumers, session), want, "the first message the session has not confirmed on this stream")
		})
	}
}
