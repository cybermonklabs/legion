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
