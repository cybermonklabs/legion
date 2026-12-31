package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type oldEndRig struct {
	mode      consumernames.Mode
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

func newOldEndRig(t *testing.T, mode consumernames.Mode, acked int, apart ...int) *oldEndRig {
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
	r := &oldEndRig{mode: mode, owner: owner, copies: testnats.StartThreeCopies(t, uri, Stream), logs: captureLogs(), session: session, filters: []string{contracts.LegacyAgentSubject(session)}}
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
		if i < acked || slices.Contains(apart, i) {
			if err := msg.Ack(); err != nil {
				t.Fatalf("ack %d: %v", seq, err)
			}
		}
	}
	pull.Stop()
	waitForAckFloor(t, r.consumers, session, r.stored[acked-1])
	r.made = r.awaitIdle(t, len(r.stored)-acked-len(apart))
	return r
}

func (r *oldEndRig) awaitIdle(t *testing.T, unacked int) (info *jetstream.ConsumerInfo) {
	t.Helper()
	waitUntil(t, "the ended pull to leave no request and no ack on its way", func() (bool, string) {
		info = consumerInfo(t, r.consumers, r.session)
		return info.NumWaiting == 0 && info.NumAckPending == unacked, fmt.Sprintf("%d pull requests wait, and %d messages have no ack", info.NumWaiting, info.NumAckPending)
	})
	return info
}

func (r *oldEndRig) another(t *testing.T) *oldEndRig {
	t.Helper()
	other := *r
	consumers, err := ConnectSessionConsumers([]string{r.copies.URL()}, 0, r.logs.logger, answered(t, WithConsumerNames(r.mode))...)
	if err != nil {
		t.Fatalf("connect another listener's session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	consumers.ackWait, consumers.pastEndWait = r.consumers.ackWait, r.consumers.pastEndWait
	other.consumers = consumers
	return &other
}

func (r *oldEndRig) handleStored(t *testing.T, consumer string) {
	t.Helper()
	pull := pullSessionNamed(t, r.consumers, r.session, consumer)
	for _, seq := range r.stored {
		if err := requireNext(t, pull, seq, "a message that comes again after the loss").Ack(); err != nil {
			t.Fatalf("ack %d: %v", seq, err)
		}
	}
	pull.Stop()
	waitForAckFloor(t, r.consumers, r.session, r.stored[4])
	r.awaitIdle(t, 0)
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

func (r *oldEndRig) resumeRecord(t *testing.T) (record SessionResumeRecord, held bool) {
	t.Helper()
	stored, err := r.owner.LastStoredMessage(testwait.Context(t), SessionResumeSubject(r.session))
	if errors.Is(err, nats.ErrMsgNotFound) {
		return record, false
	}
	if err != nil {
		t.Fatalf("read the resume record of %s: %v", r.session, err)
	}
	if err := json.Unmarshal(stored.Data, &record); err != nil {
		t.Fatalf("read the resume record %s of %s: %v", stored.Data, r.session, err)
	}
	return record, true
}

func (r *oldEndRig) requireNoResumeRecord(t *testing.T) {
	t.Helper()
	if record, held := r.resumeRecord(t); held {
		t.Fatalf("the session has the resume record %+v while NATS names an old end; want none", record)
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
		r.awaitIdle(t, 1)

		r.settle(t, start, false, true, "NATS still names the old end")
		r.copies.NameEnd(r.stored[1], testnats.PastServerClocks)
		start = r.restart(t)
		r.requireKept(t, start, true)
		r.requireNoResumeRecord(t)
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
				r.settle(t, again, false, false, "the new consumer stands before the end, whatever the one before it was handed")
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
		r.requireNoResumeRecord(t)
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
						if floor, err := r.consumers.recordResumeFloorAt(testwait.Context(t), r.session, row.handled(r), time.Time{}); !errors.Is(err, ErrOldStreamEnd) {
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
		r.requireNoResumeRecord(t)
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

func TestADeleteThatBroughtNoAnswerIsRepeatedWithWhatWasKnownOfTheLoss(t *testing.T) {
	t.Parallel()
	r := newOldEndRig(t, consumernames.ModeFixed, 5)
	ctx := testwait.Context(t)
	first := streamStateOf(t, r.consumers).firstSeq
	r.copies.NameEnd(r.stored[1], 0)
	r.requireKept(t, r.restart(t), true)
	r.copies.StoreLaterFrom(r.stored[2])
	r.copies.NameTrueEnd()
	publishStored(t, r.owner, r.filters[0], "stored after the loss")
	waitUntil(t, "the consumer to count the message that waits", func() (bool, string) {
		waits := consumerInfo(t, r.consumers, r.session).NumPending
		return waits == 1, fmt.Sprintf("it counts %d", waits)
	})
	r.consumers.SetDeleteSendFault(func(string) error { return errors.New("the delete's request was lost") })
	deleted, err := r.consumers.Delete(ctx, r.session, nil)
	r.consumers.SetDeleteSendFault(nil)
	if !errors.Is(err, errDeleteUnanswered) || deleted.Deleted || deleted.Floor != first-1 || deleted.Owed != 1 {
		t.Fatalf("Delete whose request was lost = %+v, %v; want %v, the floor %d, before the stream's first message, and the message that waits owed", deleted, err, errDeleteUnanswered, first-1)
	}
	if deleted, err := r.consumers.Delete(ctx, r.session, nil); err != nil || !deleted.Deleted || deleted.Floor != first-1 {
		t.Fatalf("the repeat of the delete = %+v, %v; want the consumer deleted and the floor %d again, since the stream lost messages that the consumer was past", deleted, err, first-1)
	}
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

func TestTheFirstOfSeveralAnswersDecidesWhichMessagesAreLater(t *testing.T) {
	t.Parallel()
	eachNamingMode(t, func(t *testing.T, mode consumernames.Mode) {
		r := newOldEndRig(t, mode, 5)
		r.consumers.pastEndWait = 3 * pastEndRereadFirst
		r.copies.NameEndLaterEachTime(r.stored[1], 4*time.Second)
		start := r.restart(t)
		r.requireKept(t, start, true)
		r.copies.StoreLaterFrom(r.stored[1])
		r.copies.NameEnd(r.stored[1], testnats.PastServerClocks)
		r.settle(t, start, true, false, "the stream stored a message more than 5 seconds after its first answer")
	})
}

func TestAQuestionIsJudgedFromTheAnswerThatTheRegistrationMet(t *testing.T) {
	t.Parallel()
	eachNamingMode(t, func(t *testing.T, mode consumernames.Mode) {
		r := newOldEndRig(t, mode, 5)
		ctx := testwait.Context(t)
		found, err := r.consumers.Ensure(ctx, r.session, r.filters, 0)
		if err != nil || found.Created {
			t.Fatalf("Ensure of a session with a consumer = %+v, %v; want it found", found, err)
		}
		r.copies.NameEnd(r.stored[1], 0)
		r.consumers.DoubtEnd(ctx, r.session, found)
		r.copies.NameEnd(r.stored[1], 9*time.Second)
		r.settle(t, found, false, true, "the message at the old end is older than the registration's answer")
		r.copies.StoreLaterFrom(r.stored[1])
		r.copies.NameEnd(r.stored[1], testnats.PastServerClocks)
		r.settle(t, found, true, false, "the stream stored a message more than 5 seconds after the registration's answer")
	})
}

func TestADoubtWhoseEndMovedWithinTheHourOutlivesAnotherSessionsDoubt(t *testing.T) {
	t.Parallel()
	eachNamingMode(t, func(t *testing.T, mode consumernames.Mode) {
		r := newOldEndRig(t, mode, 5)
		r.copies.NameEnd(r.stored[1], 0)
		start := r.restart(t)
		r.requireKept(t, start, true)
		r.handed = r.handOver(t, r.session, start.Name, r.filters[0])
		r.copies.NameEnd(r.stored[1], 50*time.Minute)
		r.settle(t, start, false, true, "the session was handed a new message since the last look")
		const other = "ses_old_end_later"
		r.copies.NameEnd(r.stored[1], 70*time.Minute)
		if start, err := r.consumers.Ensure(testwait.Context(t), other, []string{contracts.LegacyAgentSubject(other)}, r.stored[4]+1); !errors.Is(err, ErrOldStreamEnd) {
			t.Fatalf("Ensure of %s on the old end = %+v, %v; want %v", other, start, err, ErrOldStreamEnd)
		}
		r.settle(t, start, true, false, "the end has not moved for two minutes")
	})
}

func TestASessionGoesOnAtOnceWhereEveryEndCoversItsLastAcknowledgedMessage(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		again func(t *testing.T, r *oldEndRig, seen bool) (SessionConsumerStart, error)
	}{
		{"it signs off and registers", func(t *testing.T, r *oldEndRig, _ bool) (SessionConsumerStart, error) {
			ctx := testwait.Context(t)
			if deleted, err := r.consumers.Delete(ctx, r.session, nil); err != nil || !deleted.Deleted || deleted.Floor != r.stored[1] {
				t.Fatalf("Delete = %+v, %v; want the consumer deleted and the floor %d recorded", deleted, err, r.stored[1])
			}
			return r.consumers.Ensure(ctx, r.session, r.filters, 0)
		}},
		{"its relay must make the consumer again", func(t *testing.T, r *oldEndRig, seen bool) (SessionConsumerStart, error) {
			pull := pullSessionNamed(t, r.consumers, r.session, r.made.Name)
			if seen {
				for _, seq := range []uint64{r.stored[2], r.stored[4]} {
					requireNext(t, pull, seq, "a message without an ack, which the kept consumer hands out again")
				}
			}
			waitUntil(t, "the pull request to wait at the server", func() (bool, string) {
				return consumerInfo(t, r.consumers, r.session).NumWaiting > 0, "none waits"
			})
			return r.consumers.RestartAtFloorDroppingRequests(testwait.Context(t), r.session, r.filters)
		}},
	} {
		for _, lost := range []bool{false, true} {
			for _, seen := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, lost %t, its relay saw the end before %t", row.name, lost, seen), func(t *testing.T) {
					t.Parallel()
					eachNamingMode(t, func(t *testing.T, mode consumernames.Mode) {
						r := newOldEndRig(t, mode, 2, 3)
						if lost {
							r.copies.StoreLaterFrom(r.stored[4])
						}
						r.copies.NameEnd(r.stored[3], 0)
						if seen {
							r.requireKept(t, r.restart(t), true)
						}
						start, err := row.again(t, r, seen)
						if err != nil || !start.Created || start.Clamped || start.StartSeq != r.stored[2] {
							t.Fatalf("the session's new consumer = %+v, %v; want it created at once at %d, after the last message up to which it acknowledged all", start, err, r.stored[2])
						}
						if mode == consumernames.ModeFixed && start.HandedOut < r.stored[4] {
							t.Fatalf("the new consumer says that the one before it handed out mail through %d, want at least %d, which it handed out before NATS named the end %d", start.HandedOut, r.stored[4], r.stored[3])
						}
						requireNext(t, pullSessionNamed(t, r.consumers, r.session, start.Name), r.stored[2], "the first message that the session did not acknowledge")
					})
				})
			}
		}
	}
}

func TestAConsumerThatAnotherListenerMadeAfterALossIsNoLongerInDoubt(t *testing.T) {
	t.Parallel()
	registers := func(t *testing.T, r *oldEndRig, want uint64, clamped bool) {
		t.Helper()
		start, err := r.consumers.Ensure(testwait.Context(t), r.session, r.filters, 0)
		if err != nil || !start.Created || start.StartSeq != want || start.Clamped != clamped {
			t.Fatalf("the registration at the first listener = %+v, %v; want a consumer created at %d, clamped %t", start, err, want, clamped)
		}
	}
	signsOff := func(t *testing.T, r *oldEndRig) {
		t.Helper()
		if deleted, err := r.consumers.Delete(testwait.Context(t), r.session, nil); err != nil || !deleted.Deleted || deleted.Floor != r.stored[4] {
			t.Fatalf("the sign-off = %+v, %v; want the consumer deleted and the floor %d recorded", deleted, err, r.stored[4])
		}
	}
	for _, row := range []struct {
		name string
		then func(t *testing.T, first, second *oldEndRig, made SessionConsumerStart)
	}{
		{"the first listener's relay restarts it", func(t *testing.T, first, _ *oldEndRig, made SessionConsumerStart) {
			if start := first.restart(t); start.Created || start.Clamped || start.Unsettled || !start.CreatedAt.Equal(made.CreatedAt) {
				t.Fatalf("the restart at the first listener = %+v; want the consumer made at %s kept, with nothing left to settle", start, made.CreatedAt)
			}
		}},
		{"the session signs off at the first listener", func(t *testing.T, first, _ *oldEndRig, _ SessionConsumerStart) {
			signsOff(t, first)
			registers(t, first, first.stored[4]+1, false)
		}},
		{"the session signs off at the second and registers at the first", func(t *testing.T, first, second *oldEndRig, _ SessionConsumerStart) {
			signsOff(t, second)
			registers(t, first, first.stored[4]+1, false)
		}},
		{"a record without the consumer's creation is judged by the first listener's own answer", func(t *testing.T, first, second *oldEndRig, _ SessionConsumerStart) {
			signsOff(t, second)
			record, _ := second.resumeRecord(t)
			record.Created = time.Time{}
			data, err := json.Marshal(record)
			if err != nil {
				t.Fatalf("encode the resume record: %v", err)
			}
			if _, err := first.owner.publishStoredRaw(testwait.Context(t), SessionResumeSubject(first.session), data, msgIDHeader(physicalMessageID(id.New()))); err != nil {
				t.Fatalf("write the resume record as an older listener does: %v", err)
			}
			registers(t, first, streamStateOf(t, first.consumers).firstSeq, true)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			eachNamingMode(t, func(t *testing.T, mode consumernames.Mode) {
				first := newOldEndRig(t, mode, 5)
				first.copies.NameEnd(first.stored[1], -serverClocksApart)
				first.requireKept(t, first.restart(t), true)
				second := first.another(t)
				start := second.restart(t)
				second.requireKept(t, start, true)
				first.copies.StoreLaterFrom(first.stored[1])
				first.copies.NameEnd(first.stored[1], testnats.PastServerClocks)
				second.settle(t, start, true, false, "the stream stored a later message before the position")
				made := second.restart(t)
				if !made.Created || !made.Clamped {
					t.Fatalf("the restart at the second listener = %+v; want the consumer created at the stream's first message", made)
				}
				second.handleStored(t, made.Name)
				first.copies.NameTrueEnd()
				row.then(t, first, second, made)
			})
		})
	}
}

func TestAConsumerMadeAfterALossWhoseCreateHadNoAnswerIsKeptAndToldOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		again func(ctx context.Context, r *oldEndRig) (SessionConsumerStart, error)
	}{
		{"by the relay's next restart", func(ctx context.Context, r *oldEndRig) (SessionConsumerStart, error) {
			return r.consumers.RestartAtFloor(ctx, r.session, r.filters)
		}},
		{"by a registration", func(ctx context.Context, r *oldEndRig) (SessionConsumerStart, error) {
			return r.consumers.Ensure(ctx, r.session, r.filters, 0)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			eachNamingMode(t, func(t *testing.T, mode consumernames.Mode) {
				r := newOldEndRig(t, mode, 5)
				ctx := testwait.Context(t)
				first := streamStateOf(t, r.consumers).firstSeq
				r.copies.NameEnd(r.stored[1], -serverClocksApart)
				r.requireKept(t, r.restart(t), true)
				r.copies.StoreLaterFrom(r.stored[1])
				r.copies.NameEnd(r.stored[1], testnats.PastServerClocks)
				lost := errors.New("the create had no answer")
				var landed *jetstream.ConsumerInfo
				r.consumers.SetCreateFault(func(name string) error {
					config := r.consumers.freshConfig(name, r.session, first, SessionConsumerFilters(SessionOwnSubjects(r.session), r.filters))
					if mode == consumernames.ModeFixed {
						config.Metadata = nil
					}
					info, err := r.consumers.upsert(ctx, name, config, "create")
					landed = info
					return errors.Join(lost, err)
				})
				start, err := r.consumers.RestartAtFloor(ctx, r.session, r.filters)
				r.consumers.SetCreateFault(nil)
				if landed == nil {
					t.Fatalf("the restart whose create had no answer = %+v, %v, and left no consumer", start, err)
				}
				if mode == consumernames.ModeFixed {
					if !errors.Is(err, lost) {
						t.Fatalf("the restart whose create had no answer = %+v, %v; want %v", start, err, lost)
					}
					start, err = row.again(ctx, r)
				}
				if err != nil || !start.Clamped || start.Name != landed.Name || !start.CreatedAt.Equal(landed.Created) {
					t.Fatalf("the next start = %+v, %v; want the consumer %s made at %s, told as a start after a loss", start, err, landed.Name, landed.Created)
				}
				r.handleStored(t, start.Name)
				r.copies.NameTrueEnd()
				if again, err := row.again(ctx, r); err != nil || again.Created || again.Clamped || again.Unsettled || !again.CreatedAt.Equal(landed.Created) {
					t.Fatalf("the start after it = %+v, %v; want the consumer kept, and nothing told again", again, err)
				}
			})
		})
	}
}
