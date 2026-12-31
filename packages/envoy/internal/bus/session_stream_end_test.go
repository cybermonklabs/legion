package bus

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type oldEndRig struct {
	owner     *Client
	consumers *SessionConsumers
	copies    *testnats.ThreeCopies
	logs      *capturedLogs
	session   string
	filters   []string
	stored    []uint64
	handed    uint64
	made      *jetstream.ConsumerInfo
}

func newOldEndRig(t *testing.T, mode consumernames.Mode, acked int) *oldEndRig {
	t.Helper()
	uri := testnats.URL(t)
	owner, err := ConnectOwningStream([]string{uri}, answered(t)...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	if mode == consumernames.ModeFresh {
		conn := testnats.Connect(t, uri)
		t.Cleanup(conn.Close)
		if _, err := consumernames.CreateSessionBucket(testwait.Context(t), conn, ConnRequester{Conn: conn}, 1,
			consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1 << 62}); err != nil {
			t.Fatalf("create the selection bucket: %v", err)
		}
	}
	const session = "ses_old_end"
	r := &oldEndRig{owner: owner, copies: testnats.StartThreeCopies(t, uri, Stream), logs: captureLogs(), session: session, filters: []string{contracts.LegacyAgentSubject(session)}}
	r.consumers, err = ConnectSessionConsumers([]string{r.copies.URL()}, 0, r.logs.logger, answered(t, WithConsumerNames(mode))...)
	if err != nil {
		t.Fatalf("connect session consumers: %v", err)
	}
	t.Cleanup(r.consumers.Close)
	r.consumers.ackWait = pastTheDeadline(t)
	r.consumers.pastEndWait = time.Millisecond

	start, err := r.consumers.Ensure(testwait.Context(t), session, r.filters, 0)
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	for _, body := range []string{"one", "two", "three", "four", "five"} {
		r.stored = append(r.stored, publishStored(t, owner, r.filters[0], body))
	}
	pull := pullSessionNamed(t, r.consumers, session, start.Name)
	for i, seq := range r.stored {
		msg := requireNext(t, pull, seq, "a message stored for the session")
		if i < acked {
			if err := msg.Ack(); err != nil {
				t.Fatalf("ack %d: %v", seq, err)
			}
		}
	}
	pull.Stop()
	waitForAckFloor(t, r.consumers, session, r.stored[acked-1])
	waitUntil(t, "the ended pull to leave no request", func() (bool, string) {
		r.made = consumerInfo(t, r.consumers, session)
		return r.made.NumWaiting == 0, "a pull request still waits"
	})
	return r
}

func (r *oldEndRig) restart(t *testing.T) SessionConsumerStart {
	t.Helper()
	start, err := r.consumers.RestartAtFloor(testwait.Context(t), r.session, r.filters)
	if err != nil {
		t.Fatalf("RestartAtFloor: %v", err)
	}
	return start
}

func (r *oldEndRig) settle(t *testing.T, start SessionConsumerStart, wantLost, wantUnsettled bool, why string) {
	t.Helper()
	lost, unsettled, err := r.consumers.SettleEnd(testwait.Context(t), r.session, start, r.handed)
	if err != nil || lost != wantLost || unsettled != wantUnsettled {
		t.Fatalf("SettleEnd = lost %t, unsettled %t, %v; want lost %t, unsettled %t: %s", lost, unsettled, err, wantLost, wantUnsettled, why)
	}
}

func (r *oldEndRig) requireKept(t *testing.T, start SessionConsumerStart, unsettled bool) {
	t.Helper()
	info, err := r.owner.JS().ConsumerInfo(Stream, r.made.Name)
	if err != nil || !info.Created.Equal(r.made.Created) {
		t.Fatalf("the session's consumer %s is %+v, %v; want the one created at %s", r.made.Name, info, err, r.made.Created)
	}
	if start.Created || start.Name != r.made.Name || start.Unsettled != unsettled {
		t.Fatalf("the restart answered %+v; want the consumer %s kept, unsettled %t", start, r.made.Name, unsettled)
	}
}

func (r *oldEndRig) handOver(t *testing.T, session, consumer, subject string) uint64 {
	t.Helper()
	seq := publishStored(t, r.owner, subject, "handed over to "+session)
	pull := pullSessionNamed(t, r.consumers, session, consumer)
	if err := requireNext(t, pull, seq, "a message stored for the session").Ack(); err != nil {
		t.Fatalf("ack %d: %v", seq, err)
	}
	pull.Stop()
	waitForAckFloor(t, r.consumers, session, seq)
	return seq
}

func eachNamingMode(t *testing.T, run func(t *testing.T, mode consumernames.Mode)) {
	t.Helper()
	for _, mode := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		t.Run(string(mode), func(t *testing.T) {
			t.Parallel()
			run(t, mode)
		})
	}
}

func TestASessionsConsumerOutlivesAnOldEndOfTheStreamAndGoesOnDelivering(t *testing.T) {
	t.Parallel()
	eachNamingMode(t, func(t *testing.T, mode consumernames.Mode) {
		r := newOldEndRig(t, mode, 5)
		r.copies.NameEnd(r.stored[1], 0)
		start := r.restart(t)
		r.requireKept(t, start, true)
		pull := pullSessionNamed(t, r.consumers, r.session, start.Name)
		requireNext(t, pull, publishStored(t, r.owner, r.filters[0], "stored while NATS names an old end"),
			"the kept consumer delivers what the stream stores meanwhile")
		pull.Stop()

		r.settle(t, start, false, true, "NATS still names the old end")
		r.copies.NameTrueEnd()
		r.settle(t, start, false, false, "the end covers the position, whose message is older than the first answer")
		r.requireKept(t, r.restart(t), false)
	})
}

func TestASessionStartsAtTheFirstMessageOnceTheStreamIsKnownToHaveLostMessages(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		lose func(r *oldEndRig)
	}{
		{"it stored a later message before the position", func(r *oldEndRig) {
			r.copies.StoreLaterFrom(r.stored[1])
			r.copies.NameEnd(r.stored[1], testnats.PastServerClocks)
		}},
		{"its later messages passed the position", func(r *oldEndRig) {
			r.copies.StoreLaterFrom(r.stored[2])
			r.copies.NameTrueEnd()
		}},
		{"its end has not moved for two minutes", func(r *oldEndRig) { r.copies.NameEnd(r.stored[1], sessionEndQuiet) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			eachNamingMode(t, func(t *testing.T, mode consumernames.Mode) {
				r := newOldEndRig(t, mode, 5)
				first := streamStateOf(t, r.consumers).firstSeq
				r.copies.NameEnd(r.stored[1], 0)
				start := r.restart(t)
				r.requireKept(t, start, true)
				r.copies.NameEnd(r.stored[1], sessionEndQuiet-testnats.PastServerClocks)
				r.settle(t, start, false, true, "the end has not stood still for two minutes")
				row.lose(r)
				r.settle(t, start, true, false, "the stream lost messages")
				r.copies.NameEnd(r.stored[1], 0)
				if start, kept, err := r.consumers.KeepListed(testwait.Context(t), r.session, r.filters, r.made); err != nil || kept {
					t.Errorf("KeepListed after the loss = %+v, %t, %v; want the consumer not kept", start, kept, err)
				}
				again := r.restart(t)
				if !again.Created || !again.Clamped || again.StartSeq != first {
					t.Fatalf("the restart after the loss = %+v; want the consumer created at the stream's first message %d", again, first)
				}
				if again := r.restart(t); again.Created || again.Unsettled {
					t.Errorf("the next restart = %+v; want the new consumer kept, with nothing left to settle", again)
				}
			})
		})
	}
}

func TestASessionGoesOnAfterItsAckFloorWhereTheStreamLostOnlyLaterMessages(t *testing.T) {
	t.Parallel()
	eachNamingMode(t, func(t *testing.T, mode consumernames.Mode) {
		r := newOldEndRig(t, mode, 2)
		r.copies.NameEnd(r.stored[3], 0)
		start := r.restart(t)
		r.requireKept(t, start, true)
		r.copies.StoreLaterFrom(r.stored[4])
		r.copies.NameTrueEnd()
		r.settle(t, start, true, false, "the stream stored its fifth message again")
		again := r.restart(t)
		if want := r.stored[1] + 1; !again.Created || again.Clamped || again.StartSeq != want {
			t.Fatalf("the restart after the loss = %+v; want the consumer created at %d, after the last message the session handled", again, want)
		}
	})
}

func TestNoSessionConsumerIsCreatedWhileNATSNamesAnOldEnd(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		answer  func(r *oldEndRig)
		clamped bool
	}{
		{"the true end is named", func(r *oldEndRig) { r.copies.NameTrueEnd() }, false},
		{"the end has not moved for two minutes", func(r *oldEndRig) { r.copies.NameEnd(r.stored[1], sessionEndQuiet) }, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			eachNamingMode(t, func(t *testing.T, mode consumernames.Mode) {
				r := newOldEndRig(t, mode, 5)
				ctx := testwait.Context(t)
				const session = "ses_old_end_returning"
				filters, asked := []string{contracts.LegacyAgentSubject(session)}, r.stored[4]+1
				first := streamStateOf(t, r.consumers).firstSeq
				for _, answered := range []time.Duration{0, sessionEndQuiet - testnats.PastServerClocks} {
					r.copies.NameEnd(r.stored[1], answered)
					if start, err := r.consumers.Ensure(ctx, session, filters, asked); !errors.Is(err, ErrOldStreamEnd) {
						t.Fatalf("Ensure at %d on the old end %d, answered %s later, = %+v, %v; want %v", asked, r.stored[1], answered, start, err, ErrOldStreamEnd)
					}
					if info, err := r.consumers.Info(ctx, session); !errors.Is(err, ErrSessionConsumerNotFound) {
						t.Fatalf("the refused create left the consumer %+v, %v; want none", info, err)
					}
				}
				row.answer(r)
				start, err := r.consumers.Ensure(ctx, session, filters, asked)
				want := asked
				if row.clamped {
					want = first
				}
				if err != nil || !start.Created || start.StartSeq != want || start.Clamped != row.clamped {
					t.Fatalf("Ensure once it is known = %+v, %v; want the consumer created at %d", start, err, want)
				}
			})
		})
	}
}

func TestARestartThatMustMakeTheConsumerAgainDeletesNothingWhileNATSNamesAnOldEnd(t *testing.T) {
	t.Parallel()
	eachNamingMode(t, func(t *testing.T, mode consumernames.Mode) {
		r := newOldEndRig(t, mode, 5)
		ctx := testwait.Context(t)
		pullSessionNamed(t, r.consumers, r.session, r.made.Name)
		waitUntil(t, "the pull request to wait at the server", func() (bool, string) {
			return consumerInfo(t, r.consumers, r.session).NumWaiting > 0, "none waits"
		})
		r.copies.NameEnd(r.stored[1], 0)
		if start, err := r.consumers.RestartAtFloorDroppingRequests(ctx, r.session, r.filters); !errors.Is(err, ErrOldStreamEnd) {
			t.Fatalf("a restart past the waiting request on the old end = %+v, %v; want %v", start, err, ErrOldStreamEnd)
		}
		r.requireKept(t, SessionConsumerStart{Name: r.made.Name}, false)
		r.copies.NameTrueEnd()
		start, err := r.consumers.RestartAtFloorDroppingRequests(ctx, r.session, r.filters)
		if want := r.stored[4] + 1; err != nil || !start.Created || start.Clamped || start.StartSeq != want {
			t.Fatalf("the restart once the true end is named = %+v, %v; want the consumer created at %d", start, err, want)
		}
	})
}

func TestASessionsOtherPositionsDoNotStartItsDoubtAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		handled func(r *oldEndRig) uint64
		lost    time.Duration
	}{
		{"a position it was handed before the old end", func(r *oldEndRig) uint64 { return r.stored[4] }, 2 * time.Minute},
		{"a later one, which the stream went on to", func(r *oldEndRig) uint64 { return r.stored[4] + 1 }, 3 * time.Minute},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			eachNamingMode(t, func(t *testing.T, mode consumernames.Mode) {
				r := newOldEndRig(t, mode, 2)
				r.copies.NameEnd(r.stored[1], 0)
				start := r.restart(t)
				r.requireKept(t, start, true)
				for after := time.Minute; after < row.lost; after += time.Minute {
					r.copies.NameEnd(r.stored[1], after)
					if after == time.Minute {
						if floor, err := r.consumers.recordResumeFloorAt(testwait.Context(t), r.session, row.handled(r)); !errors.Is(err, ErrOldStreamEnd) {
							t.Fatalf("a resume floor recorded while NATS names an old end = %d, %v; want %v", floor, err, ErrOldStreamEnd)
						}
					}
					r.settle(t, start, false, true, "the end has not stood still for two minutes")
				}
				r.copies.NameEnd(r.stored[1], row.lost+testnats.PastServerClocks)
				r.settle(t, start, true, false, "the end has not moved for two minutes")
			})
		})
	}
}

func TestNewMessagesStartTheTwoMinutesAgainAndTheFirstAnswerStillDecides(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		laterFrom func(r *oldEndRig) uint64
		lost      bool
	}{
		{"a stream that lost nothing", func(r *oldEndRig) uint64 { return r.stored[4] + 1 }, false},
		{"a stream that lost messages and grew past the position", func(r *oldEndRig) uint64 { return r.stored[2] }, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			eachNamingMode(t, func(t *testing.T, mode consumernames.Mode) {
				r := newOldEndRig(t, mode, 5)
				r.copies.NameEnd(r.stored[1], 0)
				start := r.restart(t)
				r.requireKept(t, start, true)
				r.copies.StoreLaterFrom(row.laterFrom(r))
				for after := time.Minute; after <= 3*time.Minute; after += time.Minute {
					r.handed = r.handOver(t, r.session, start.Name, r.filters[0])
					r.copies.NameEnd(r.stored[1], after)
					r.settle(t, start, false, true, "the session was handed a new message since the last look")
				}
				r.requireKept(t, r.restart(t), true)
				r.copies.NameTrueEnd()
				r.settle(t, start, row.lost, false, "the message at the position of the first answer decides")
				if !row.lost {
					r.requireKept(t, r.restart(t), false)
				}
			})
		})
	}
}

func TestTwoSessionsBehindOneOldEndAreJudgedApart(t *testing.T) {
	t.Parallel()
	eachNamingMode(t, func(t *testing.T, mode consumernames.Mode) {
		r := newOldEndRig(t, mode, 5)
		ctx := testwait.Context(t)
		const other = "ses_old_end_other"
		filters := []string{contracts.LegacyAgentSubject(other)}
		made, err := r.consumers.Ensure(ctx, other, filters, 0)
		if err != nil {
			t.Fatalf("Ensure %s: %v", other, err)
		}
		first := streamStateOf(t, r.consumers).firstSeq
		r.handOver(t, other, made.Name, filters[0])
		between := r.handOver(t, r.session, r.made.Name, r.filters[0])
		r.handOver(t, r.session, r.made.Name, r.filters[0])

		restartOther := func(unsettled bool) SessionConsumerStart {
			t.Helper()
			start, err := r.consumers.RestartAtFloor(ctx, other, filters)
			if err != nil || start.Created || start.Name != made.Name || start.Unsettled != unsettled {
				t.Fatalf("the restart of %s = %+v, %v; want the consumer %s kept, unsettled %t", other, start, err, made.Name, unsettled)
			}
			return start
		}
		r.copies.NameEnd(r.stored[1], 0)
		start, otherStart := r.restart(t), restartOther(true)
		r.requireKept(t, start, true)

		r.copies.StoreLaterFrom(between)
		r.copies.NameEnd(between, testnats.PastServerClocks)
		r.settle(t, start, true, false, "the stream stored a later message before the session's position")
		if lost, unsettled, err := r.consumers.SettleEnd(ctx, other, otherStart, 0); lost || unsettled || err != nil {
			t.Fatalf("SettleEnd of %s = lost %t, unsettled %t, %v; want neither: its position stands before the cut", other, lost, unsettled, err)
		}
		if again := r.restart(t); !again.Created || !again.Clamped || again.StartSeq != first {
			t.Fatalf("the restart after the loss = %+v; want the consumer created at the stream's first message %d", again, first)
		}
		restartOther(false)
	})
}

func TestADeleteWaitsUntilTheOldEndIsSettledAndRecordsThePosition(t *testing.T) {
	t.Parallel()
	eachNamingMode(t, func(t *testing.T, mode consumernames.Mode) {
		r := newOldEndRig(t, mode, 5)
		ctx := testwait.Context(t)
		r.copies.NameEnd(r.stored[1], 0)
		if deleted, err := r.consumers.Delete(ctx, r.session, nil); !errors.Is(err, ErrOldStreamEnd) || deleted.Deleted {
			t.Fatalf("Delete on the old end = %+v, %v; want nothing deleted and %v", deleted, err, ErrOldStreamEnd)
		}
		r.requireKept(t, SessionConsumerStart{Name: r.made.Name}, false)
		r.copies.NameTrueEnd()
		if deleted, err := r.consumers.Delete(ctx, r.session, nil); err != nil || !deleted.Deleted || deleted.Floor != r.stored[4] {
			t.Fatalf("Delete once the true end is named = %+v, %v; want the consumer deleted and its floor %d recorded", deleted, err, r.stored[4])
		}
		start, err := r.consumers.Ensure(ctx, r.session, r.filters, 0)
		if want := r.stored[4] + 1; err != nil || !start.Created || start.Clamped || start.StartSeq != want {
			t.Fatalf("the consumer after the delete = %+v, %v; want it created at %d", start, err, want)
		}
	})
}

func TestASessionThatSignedOffAfterALossComesBackAtTheFirstMessage(t *testing.T) {
	t.Parallel()
	eachNamingMode(t, func(t *testing.T, mode consumernames.Mode) {
		r := newOldEndRig(t, mode, 5)
		ctx := testwait.Context(t)
		first := streamStateOf(t, r.consumers).firstSeq
		r.copies.NameEnd(r.stored[1], 0)
		r.requireKept(t, r.restart(t), true)
		r.copies.StoreLaterFrom(r.stored[2])
		r.copies.NameTrueEnd()
		if deleted, err := r.consumers.Delete(ctx, r.session, nil); err != nil || !deleted.Deleted || deleted.Floor != first-1 {
			t.Fatalf("Delete once the stream passed the position = %+v, %v; want the consumer deleted and the floor %d, before the stream's first message", deleted, err, first-1)
		}
		if start, err := r.consumers.Ensure(ctx, r.session, r.filters, r.stored[4]+1); err != nil || !start.Created || start.StartSeq != first {
			t.Fatalf("the consumer after the delete = %+v, %v; want it created at the stream's first message %d", start, err, first)
		}
	})
}

func TestAnEndThatGrowsStartsTheTwoMinutesAgain(t *testing.T) {
	t.Parallel()
	eachNamingMode(t, func(t *testing.T, mode consumernames.Mode) {
		r := newOldEndRig(t, mode, 5)
		ctx := testwait.Context(t)
		const session = "ses_old_end_growing"
		filters := []string{contracts.LegacyAgentSubject(session)}
		first := streamStateOf(t, r.consumers).firstSeq
		for _, look := range []struct {
			end      uint64
			answered time.Duration
		}{
			{r.stored[1], 0},
			{r.stored[2], time.Minute},
			{r.stored[2], time.Minute + sessionEndQuiet - testnats.PastServerClocks},
		} {
			r.copies.NameEnd(look.end, look.answered)
			if start, err := r.consumers.Ensure(ctx, session, filters, r.stored[4]+1); !errors.Is(err, ErrOldStreamEnd) {
				t.Fatalf("Ensure on the old end %d, answered %s later, = %+v, %v; want %v", look.end, look.answered, start, err, ErrOldStreamEnd)
			}
		}
		r.copies.NameEnd(r.stored[2], time.Minute+sessionEndQuiet)
		if start, err := r.consumers.Ensure(ctx, session, filters, r.stored[4]+1); err != nil || !start.Clamped || start.StartSeq != first {
			t.Fatalf("Ensure two minutes after the end grew = %+v, %v; want the consumer created at the stream's first message %d", start, err, first)
		}
	})
}

func TestTheClientsPositionCountsAsLostOnlyOnceTheStreamIsKnownToHaveLostIt(t *testing.T) {
	t.Parallel()
	r := newOldEndRig(t, consumernames.ModeFixed, 5)
	streamID := streamStateOf(t, r.consumers).id
	require := func(seq uint64, want bool, why string) {
		t.Helper()
		if lost, err := r.consumers.LostClientPosition(testwait.Context(t), r.session, streamID, seq); err != nil || lost != want {
			t.Fatalf("LostClientPosition at %d = %t, %v; want %t: %s", seq, lost, err, want, why)
		}
	}
	last := r.stored[4]
	r.copies.NameEnd(r.stored[1], 0)
	require(last, false, "the first old answer tells nothing")
	r.copies.NameEnd(r.stored[1], testnats.PastServerClocks)
	require(last, false, "the message at the old end is older than the first answer")
	r.copies.StoreLaterFrom(r.stored[1])
	for range 2 {
		require(last, true, "the stream stored a later message before the position")
	}
	require(r.stored[0], false, "the stream holds the message at an earlier position")
	require(last, false, "the position is compared anew after another one")
	if lost, err := r.consumers.LostClientPosition(testwait.Context(t), r.session, "another stream", last); err != nil || !lost {
		t.Fatalf("LostClientPosition on another stream = %t, %v; want true", lost, err)
	}
	r.copies.NameTrueEnd()
	r.requireKept(t, r.restart(t), false)
}

func TestTheClientsPositionPastTheEndOfAStreamOfOneCopyIsLostAtOnce(t *testing.T) {
	t.Parallel()
	owner, consumers, _ := sessionConsumersLogging(t)
	consumers.pastEndWait = time.Millisecond
	const session = "ses_one_copy"
	filters := []string{contracts.LegacyAgentSubject(session)}
	made, err := consumers.Ensure(testwait.Context(t), session, filters, 0)
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	last := publishStored(t, owner, filters[0], "one")
	for _, seq := range []uint64{last + 1, last + pastTheEnd} {
		if lost, err := consumers.LostClientPosition(testwait.Context(t), session, made.StreamID, seq); err != nil || !lost {
			t.Fatalf("LostClientPosition at %d past the end %d = %t, %v; want true", seq, last, lost, err)
		}
	}
	if start, err := consumers.RestartAtFloor(testwait.Context(t), session, filters); err != nil || start.Created {
		t.Fatalf("the restart = %+v, %v; want the consumer kept: its own position is inside the stream", start, err)
	}
}

func TestTheSessionsThatHoldOneAnswerShareItsMessageReads(t *testing.T) {
	t.Parallel()
	r := newOldEndRig(t, consumernames.ModeFixed, 5)
	var reads atomic.Int64
	r.copies.BeforeEachMessageRead(func() { reads.Add(1) })
	for answers := range int64(2) {
		state := streamStateOf(t, r.consumers)
		var asking sync.WaitGroup
		for range 8 {
			asking.Go(func() {
				if at, err := r.consumers.storedAt(state.stored)(testwait.Context(t), r.stored[1]); err != nil || at.IsZero() {
					t.Errorf("read when the message at %d was stored: %s, %v", r.stored[1], at, err)
				}
			})
		}
		asking.Wait()
		if got := reads.Load(); got != answers+1 {
			t.Fatalf("NATS was asked %d times about one message for %d answers about the stream; want one each", got, answers+1)
		}
	}
}
