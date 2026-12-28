package bus

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestStreamLossMemoryChecksAnOlderMessageAfterANewerPulledMessageIsIntact(t *testing.T) {
	t.Parallel()
	srv, uri := testnats.Start(t)
	r := startTwoSessions(t, uri, consumernames.ModeFixed)
	r.loseEveryMessage(t, srv)
	publishStored(t, r.owner, r.first.agent, "replaces the remembered end")
	intact := publishStored(t, r.owner, r.first.agent, "newer and intact")
	pull := pullSessionNamed(t, r.listener, r.first.id, r.first.consumer)
	if err := requireNext(t, pull, intact, "the intact message pulled after the loss").Ack(); err != nil {
		t.Fatalf("ack the intact message: %v", err)
	}
	pull.Stop()
	if _, err := r.listener.streamState(testwait.Context(t)); err != nil {
		t.Fatalf("read the stream after the newer message was pulled: %v", err)
	}
	r.delete(t, r.first)
	_, record := lastRecordAt(t, r.owner, r.first.id)
	if losses, ok := record["losses"].([]any); !ok || len(losses) != 1 {
		t.Fatalf("the record holds %v; want the loss of the older remembered message, despite the newer intact pulled message", record)
	}
}

func TestStreamLossMemoryOverItsCapDropsItsOldestMessagesButTheOneReadNext(t *testing.T) {
	t.Parallel()
	stored := func(second int) storedEnd { return storedEnd{seq: uint64(second), time: time.Unix(int64(second), 0)} }
	l := &streamLosses{streamID: "stream", unchecked: []storedEnd{stored(1), stored(2), stored(3)}}
	var want []uint64
	for second := 4; len(l.pulled) < rememberedMost-1; second++ {
		l.pulled, want = append(l.pulled, stored(second)), append(want, uint64(second))
	}
	l.take("stream", stored(100))
	var kept []uint64
	for _, message := range l.unchecked[1:] {
		kept = append(kept, message.seq)
	}
	slices.Sort(kept)
	if l.unchecked[0].seq != 1 || !slices.Equal(kept, want) {
		t.Fatalf("the memory holds %d and then %v, want 1, the one that is read next, and then the newest %v", l.unchecked[0].seq, kept, want)
	}
}

func TestStreamLossMemoryIsEmptiedByAnotherStreamAndNotByTheFirstOneRead(t *testing.T) {
	t.Parallel()
	stored := func(seq uint64) storedEnd { return storedEnd{seq: seq, time: time.Unix(int64(seq), 0)} }
	l := &streamLosses{pulled: []storedEnd{stored(7)}}
	l.take("stream", stored(9))
	if !slices.Equal(l.unchecked, []storedEnd{stored(7)}) {
		t.Fatalf("after the first read of the stream the memory checks %v, want the message pulled before it, at 7", l.unchecked)
	}
	l.take("another stream", stored(2))
	if len(l.unchecked) != 0 || !slices.Equal(l.pulled, []storedEnd{stored(2)}) {
		t.Fatalf("after the read of another stream the memory checks %v and holds %v, want none of the first stream's messages", l.unchecked, l.pulled)
	}
}

func TestStreamLossMemoryKeepsThePresentEndWhenACheckEndsAtALoss(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	owner, consumers := streamOwner(t, uri), sessionListener(t, uri, nil)
	ctx := testwait.Context(t)
	store := func(body string) uint64 {
		t.Helper()
		return publishStored(t, owner, contracts.LegacyAgentSubject("ses_loss_present_end"), body)
	}
	read := func() {
		t.Helper()
		if _, err := consumers.checkedState(ctx, consumers.joinStreamRead(), 0); err != nil {
			t.Fatalf("read the stream: %v", err)
		}
	}
	store("survives both losses")
	lose := loseBackTo(t, uri)
	read()
	pulled, err := owner.storedAt(ctx, store("pulled, then lost"))
	if err != nil {
		t.Fatalf("read the message to remember as pulled: %v", err)
	}
	consumers.rememberPulled(pulled.seq, pulled.time)
	lose()
	store("the end when the first loss is found, then lost")
	read()
	lose()
	store("stored after the second loss")
	read()
	if losses := consumers.carriedLosses(); len(losses) != 2 {
		t.Fatalf("the listener knows the losses %v, want both: the second took only the message that was the end when the first was found", losses)
	}
}

func TestACallWithTimeToSpareStopsWaitingForACheckThatNeverAnswers(t *testing.T) {
	t.Parallel()
	const session = "ses_loss_check_unanswered"
	uri := testnats.URL(t)
	streamOwner(t, uri)
	serving := sessionListener(t, uri, nil)
	ctx, subjects := testwait.Context(t), []string{contracts.LegacyAgentSubject(session)}
	if _, err := serving.Ensure(ctx, session, subjects, 0); err != nil {
		t.Fatalf("create the session's consumer: %v", err)
	}
	listed, err := serving.ListSessionConsumers(ctx)
	if err != nil || listed[session] == nil {
		t.Fatalf("list the consumers: %v, %d listed, want %s among them", err, len(listed), session)
	}

	relay := testnats.StartUnansweredRelayOn(t, uri, storedMessageAPI)
	start := time.Now()
	caller := movedAtTheGiveUp(t, clocktest.New(start))
	starting := sessionListener(t, relay.URL(), nil, WithClock(caller))
	starting.ackWait, starting.losses.clock = serving.ackWait, clocktest.New(start)
	relay.Arm(1)
	unended, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	keep := runCall(func() (bool, error) {
		_, kept, err := starting.KeepListed(unended, session, subjects, listed[session])
		return kept, err
	})
	testnats.AwaitSent(t, relay, 1, "the check's read of the last record on the resume lane", keep.done)
	bound := start.Add(lossCheckWait)
	caller.AwaitArmedAt(t, "the end of the caller's wait for the check", bound)
	requireNothingYet(t, keep.done, "the end of the keep")
	caller.Set(bound)
	if kept, err := keep.await(t, "the keep to go on without the check's result"); err != nil || !kept {
		t.Fatalf("the keep of a healthy listed consumer without the check's result = %t, %v; want it kept", kept, err)
	}
}

func TestALossOfManyRememberedMessagesIsOneLossBesideAnEarlierOne(t *testing.T) {
	t.Parallel()
	const remembered = 20
	for _, tc := range []struct {
		name          string
		checksBefore  int
		oldestIsKnown bool
	}{
		{name: "messages follow the loss at once"},
		{name: "nothing follows the loss until two checks have found it", checksBefore: 2},
		{name: "another listener's record names the loss by its oldest message", oldestIsKnown: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			uri, logs := testnats.URL(t), captureLogs()
			owner, consumers := streamOwner(t, uri), sessionListener(t, uri, logs.logger)
			ctx, heard := testwait.Context(t), make(chan time.Time, 2*lossesMost)
			consumers.SetStreamLossObserver(func(first time.Time) { heard <- first })
			store := func(body string) storedEnd {
				t.Helper()
				message, err := owner.storedAt(ctx, publishStored(t, owner, contracts.LegacyAgentSubject("ses_one_loss"), body))
				if err != nil {
					t.Fatalf("read the message %q: %v", body, err)
				}
				return message
			}
			read := func() sessionStreamState {
				t.Helper()
				state, err := consumers.checkedState(ctx, consumers.joinStreamRead(), 0)
				if err != nil {
					t.Fatalf("read the stream: %v", err)
				}
				return state
			}
			store("survives both losses")
			lose := loseBackTo(t, uri)
			earlier := store("the end, then lost by the earlier loss")
			read()
			lose()
			afterEarlier := store("stored after the earlier loss")
			read()
			if known := consumers.carriedLosses(); !slices.Equal(known, []string{recordTime(earlier.time)}) {
				t.Fatalf("set-up: the listener knows the losses %v, want the earlier one, at %s", known, recordTime(earlier.time))
			}
			lose = loseBackTo(t, uri)
			var lost []storedEnd
			for range remembered {
				message := store("pulled, then lost by the later loss")
				lost = append(lost, message)
				consumers.losses.second = 0
				consumers.rememberPulled(message.seq, message.time)
			}
			lose()
			for range tc.checksBefore {
				read()
			}
			afterLater := store("stored after the later loss")
			for range remembered {
				store("fills the lost sequences")
			}
			if tc.oldestIsKnown {
				if err := consumers.learnLoss(ctx, lost[0].time); err != nil {
					t.Fatalf("learn of the later loss by its oldest message: %v", err)
				}
			}
			state, l := read(), &consumers.losses
			for checks := 1; len(l.unchecked) > 0 || len(l.pulled) > 1; checks++ {
				if checks > remembered {
					t.Fatalf("after %d checks the memory still holds %d messages unchecked and %d for the next check", checks, len(l.unchecked), len(l.pulled))
				}
				state = read()
			}
			if known, want := consumers.carriedLosses(), []string{recordTime(earlier.time), recordTime(lost[remembered-1].time)}; !slices.Equal(known, want) {
				t.Errorf("the listener knows the losses %v, want the earlier one and the later one once, by its newest message: %v", known, want)
			}
			if lines := logs.recordsWithMsg(t, "the stream lost its newest messages"); len(lines) != 2 {
				t.Errorf("the listener logged %d lines for the two losses: %v", len(lines), lines)
			}
			ended, cancel := context.WithCancel(ctx)
			cancel()
			for _, message := range lost {
				if err := consumers.learnLoss(ended, message.time); err != nil {
					t.Errorf("a message of the known loss, stored at %s, costs another read of the stream: %v", message.time, err)
				}
			}
			var firsts []time.Time
			for range len(heard) {
				firsts = append(firsts, <-heard)
			}
			if !slices.EqualFunc(firsts, []time.Time{afterEarlier.time, afterLater.time}, time.Time.Equal) {
				t.Errorf("the observer heard %v, want each loss once: %v and %v", firsts, afterEarlier.time, afterLater.time)
			}
			if judged := consumers.judge(state, false, state.lastSeq+1, datedStart{seq: state.lastSeq + 1}); judged.start != afterEarlier.seq {
				t.Errorf("a position older than both losses starts again at %d, want %d, the first message after the earlier loss, and not %d, the first after the later one", judged.start, afterEarlier.seq, afterLater.seq)
			}
		})
	}
}

func TestTheOldestOfSeventeenLossesStaysForgotten(t *testing.T) {
	t.Parallel()
	uri, logs := testnats.URL(t), captureLogs()
	owner, consumers := streamOwner(t, uri), sessionListener(t, uri, logs.logger)
	ctx := testwait.Context(t)
	afterOldest, err := owner.storedAt(ctx, publishStored(t, owner, contracts.LegacyAgentSubject("ses_forgotten_loss"), "stored after the oldest loss"))
	if err != nil {
		t.Fatalf("read the first message after the oldest loss: %v", err)
	}
	oldest := afterOldest.time.Add(-10 * time.Second)
	later := func(loss int) time.Time { return afterOldest.time.Add(time.Duration(loss) * time.Millisecond) }
	consumers.losses.known = []streamLoss{{from: oldest, at: oldest, first: afterOldest}}
	for loss := 1; loss < lossesMost; loss++ {
		first := storedEnd{seq: afterOldest.seq + uint64(loss), time: later(loss).Add(time.Microsecond)}
		consumers.losses.known = append(consumers.losses.known, streamLoss{from: later(loss), at: later(loss), first: first})
	}
	seventeenth := later(lossesMost)
	for _, at := range []time.Time{seventeenth, oldest, oldest.Add(5 * time.Second)} {
		if err := consumers.learnLoss(ctx, at); err != nil {
			t.Fatalf("learn of a loss at %s: %v", at, err)
		}
	}
	known := consumers.carriedLosses()
	if len(known) != lossesMost || known[0] != recordTime(later(1)) || known[lossesMost-1] != recordTime(seventeenth) {
		t.Errorf("the listener knows the losses %v, want the %d newest of the seventeen", known, lossesMost)
	}
	if lines := logs.recordsWithMsg(t, "the listener forgets the oldest of the stream's losses, since it keeps no more"); len(lines) != 1 {
		t.Errorf("the listener logged that it forgets a loss %d times, want once, also when another message of that loss is learned: %v", len(lines), lines)
	}
}

func TestTheEndOfAReadWhoseCheckGotNoPlaceIsRemembered(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	owner, consumers := streamOwner(t, uri), sessionListener(t, uri, nil)
	ctx := testwait.Context(t)
	store := func(body string) {
		t.Helper()
		publishStored(t, owner, contracts.LegacyAgentSubject("ses_no_place"), body)
	}
	store("survives the loss")
	lose := loseBackTo(t, uri)
	store("the end of the read whose check gets no place")

	start := time.Now()
	held := clocktest.New(start)
	consumers.losses.clock = held
	consumers.losses.checking <- struct{}{}
	read := consumers.joinStreamRead()
	if _, err := read.wait(ctx); err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	held.AwaitArmedAt(t, "the end of the check's wait for its place", start.Add(lossCheckWait))
	held.Set(start.Add(lossCheckWait))
	testwait.Receive(t, "the check to give up its place", read.checked)
	testwait.Receive(t, "the place that the test took", consumers.losses.checking)
	consumers.losses.clock = nil

	lose()
	store("stored after the loss")
	if _, err := consumers.checkedState(ctx, consumers.joinStreamRead(), 0); err != nil {
		t.Fatalf("read the stream after the loss: %v", err)
	}
	if losses := consumers.carriedLosses(); len(losses) != 1 {
		t.Fatalf("the listener knows the losses %v, want the one: it had read the lost message as the stream's end", losses)
	}
}
