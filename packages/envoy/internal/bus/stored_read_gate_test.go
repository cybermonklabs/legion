//go:build testhooks

package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// readsInHand connects a client whose reads by number reach the test in the server's place.
func readsInHand(t *testing.T, options ...ConnectOption) (*Client, <-chan *nats.Msg) {
	t.Helper()
	const standIn = "test.reads-by-number"
	url := testnats.URL(t)
	conn := testnats.Connect(t, url)
	requests := make(chan *nats.Msg, 64)
	if _, err := conn.ChanSubscribe(standIn, requests); err != nil {
		t.Fatalf("stand in for the server's reads: %v", err)
	}
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the stand-in's subscription: %v", err)
	}
	relay := testnats.StartUnansweredRelayOn(t, url, storedMessageAPI)
	relay.Misdirect(0, math.MaxInt, standIn)
	return serverClient(t, relay.URL(), options...), requests
}

func askedNumber(t *testing.T, request *nats.Msg) uint64 {
	t.Helper()
	var asked struct {
		Sequence uint64 `json:"seq"`
	}
	if err := json.Unmarshal(request.Data, &asked); err != nil || asked.Sequence == 0 {
		t.Fatalf("a read of the stream asked %s, want one number: %v", request.Data, err)
	}
	return asked.Sequence
}

func answerRead(t *testing.T, request *nats.Msg) {
	t.Helper()
	if err := request.Respond(fmt.Appendf(nil, `{"message":{"subject":"notifications.agent.ses_gate","seq":%d}}`, askedNumber(t, request))); err != nil {
		t.Fatalf("answer the read %s: %v", request.Data, err)
	}
}

func readByNumber(ctx context.Context, client *Client, number uint64) error {
	if number%2 == 0 {
		_, err := client.StoredMessageExists(ctx, number)
		return err
	}
	_, err := client.StoredMessageAtInTurn(ctx, number)
	return err
}

func beginReads(ctx context.Context, client *Client, first, last uint64) <-chan error {
	ended := make(chan error, last-first+1)
	for number := first; number <= last; number++ {
		go func() { ended <- readByNumber(ctx, client, number) }()
	}
	return ended
}

func TestASilentServerGetsFourReadsByNumberAndEachOnce(t *testing.T) {
	t.Parallel()
	const callers = 12
	client, requests := readsInHand(t)
	ended := beginReads(testwait.Context(t), client, 1, callers)
	var open []*nats.Msg
	for range StoredReadsAtOnce {
		open = append(open, testwait.Receive(t, "a read by number", requests))
	}
	testwait.Quiet(t, "a fifth request, or a second one of one of the four reads,", requests, 5*time.Second,
		"the reads wait for as long as the server is silent and no state says that no other request will follow; a read that is sent again after leaderReadTry, and after twice that, falls into the span twice")
	numbers := map[uint64]int{}
	for answered := range callers {
		numbers[askedNumber(t, open[0])]++
		answerRead(t, open[0])
		open = open[1:]
		if answered < callers-StoredReadsAtOnce {
			open = append(open, testwait.Receive(t, "the read that waited for the place", requests))
		}
	}
	for range callers {
		if err := testwait.Receive(t, "a read's end", ended); err != nil {
			t.Errorf("a read that the server answered: %v", err)
		}
	}
	if len(numbers) != callers || len(requests) != 0 {
		t.Errorf("the server got the numbers %v and %d requests more, want each of the %d numbers once", numbers, len(requests), callers)
	}
}

func TestReadsByNumberAreHeldOnceOneGetsNoAnswerUntilTheyResume(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	client, requests := readsInHand(t, WithClock(fake), WithRequestWait(storedMessageWait))
	ctx := testwait.Context(t)
	ended := beginReads(ctx, client, 1, StoredReadsAtOnce)
	began := fake.Now()
	for i := range StoredReadsAtOnce {
		if i > 0 {
			turn := began.Add(time.Duration(i) * storedReadStep)
			fake.AwaitArmedAt(t, "the next read's turn", turn)
			fake.Set(turn)
		}
		testwait.Receive(t, "a read by number", requests)
	}
	last := fake.Now().Add(storedMessageWait)
	fake.AwaitArmedAt(t, "the end of the last read's wait", last)
	waiting := beginReads(ctx, client, 101, 103)
	fake.Set(last)
	for range StoredReadsAtOnce {
		if err := testwait.Receive(t, "the end of a read that got no answer", ended); !errors.Is(err, ErrStoredReadUnanswered) || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("a read that got no answer in %s ended with %v, want %v and its deadline", storedMessageWait, err, ErrStoredReadUnanswered)
		}
	}
	for range 3 {
		if err := testwait.Receive(t, "the end of a read that waited for a place", waiting); !errors.Is(err, ErrStoredReadsHeld) {
			t.Errorf("a read that waited behind those without an answer ended with %v, want %v", err, ErrStoredReadsHeld)
		}
	}
	if err := readByNumber(ctx, client, 104); !errors.Is(err, ErrStoredReadsHeld) {
		t.Errorf("a read after those without an answer ended with %v, want %v", err, ErrStoredReadsHeld)
	}
	copied := make(chan error, 1)
	go func() {
		_, err := client.StoredCopyAt(ctx, 106)
		copied <- err
	}()
	copyRead := testwait.Receive(t, "the read of a stored copy while the reads by number are held", requests)
	if number := askedNumber(t, copyRead); number != 106 {
		t.Fatalf("the server got a read of %d, want the stored copy's 106 alone", number)
	}
	answerRead(t, copyRead)
	if err := testwait.Receive(t, "the end of the stored copy's read", copied); err != nil {
		t.Errorf("the read of a stored copy while the reads by number are held: %v", err)
	}
	client.ResumeStoredReads()
	resumed := beginReads(ctx, client, 105, 105)
	request := testwait.Receive(t, "the first read once they resume", requests)
	if number := askedNumber(t, request); number != 105 {
		t.Fatalf("the server got a read of %d, want 105 alone after the reads resumed", number)
	}
	answerRead(t, request)
	if err := testwait.Receive(t, "the end of the read after the reads resumed", resumed); err != nil {
		t.Errorf("the read after the reads resumed: %v", err)
	}
}

// TestAKeptReadIsNotHeldAndHoldsNoOtherRead: the kept-role sweep and drain read by number in their
// turn (KeptMessageAtInTurn, and StoredMessageAtOn over it), but a hold does not stop them, and their
// own lost answers hold no other read. Only the expiry walk lifts a hold, once a presence cycle, so a
// held kept read would stop a role's drain until then; main's kept reads take no place at all.
func TestAKeptReadIsNotHeldAndHoldsNoOtherRead(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	client, requests := readsInHand(t, WithClock(fake), WithRequestWait(storedMessageWait))
	ctx := testwait.Context(t)
	kept := func(number uint64) <-chan error {
		ended := make(chan error, 1)
		go func() {
			_, err := client.StoredMessageAtOn(ctx, KeptTopicPrefix+">", number)
			ended <- err
		}()
		return ended
	}
	sent := func(what string, ended <-chan error, number uint64) *nats.Msg {
		t.Helper()
		select {
		case err := <-ended:
			t.Fatalf("%s ended with %v before the server got it, want it sent", what, err)
		case request := <-requests:
			if asked := askedNumber(t, request); asked != number {
				t.Fatalf("the server got a read of %d, want %s's %d", asked, what, number)
			}
			return request
		case <-ctx.Done():
			t.Fatalf("%s: %v", what, ctx.Err())
		}
		return nil
	}
	lose := func(what string, ended <-chan error) {
		t.Helper()
		end := fake.Now().Add(storedMessageWait)
		fake.AwaitArmedAt(t, "the end of the wait of "+what, end)
		fake.Set(end)
		if err := testwait.Receive(t, "the end of "+what, ended); !errors.Is(err, ErrStoredReadUnanswered) {
			t.Fatalf("%s ended with %v, want %v", what, err, ErrStoredReadUnanswered)
		}
	}

	first := beginReads(ctx, client, 1, 1)
	sent("the expiry walk's read", first, 1)
	lose("the expiry walk's read", first)
	if err := readByNumber(ctx, client, 2); !errors.Is(err, ErrStoredReadsHeld) {
		t.Fatalf("a read by number after the one without an answer ended with %v, want %v", err, ErrStoredReadsHeld)
	}
	held := kept(3)
	answerRead(t, sent("the kept read while the reads by number are held", held, 3))
	if err := testwait.Receive(t, "the end of the kept read while the reads by number are held", held); err != nil {
		t.Errorf("the kept read while the reads by number are held: %v", err)
	}

	client.ResumeStoredReads()
	lost := kept(5)
	turn := fake.Now().Add(storedReadStep)
	fake.AwaitArmedAt(t, "the kept read's turn", turn)
	fake.Set(turn)
	sent("the kept read that gets no answer", lost, 5)
	lose("the kept read that gets no answer", lost)
	after := beginReads(ctx, client, 7, 7)
	answerRead(t, sent("the read by number after the kept read without an answer", after, 7))
	if err := testwait.Receive(t, "the end of the read by number after the kept read without an answer", after); err != nil {
		t.Errorf("the read by number after the kept read without an answer: %v", err)
	}
}

func TestAHeldGateHoldsNoReadThatTellsARemovedMessageFromAnUnreadableOne(t *testing.T) {
	t.Parallel()
	const (
		subject  = "notifications.agent.ses_gate"
		readable = `{"is":"readable"}`
		removed  = `{"is":"removed"}`
		damaged  = `{"is":"damaged"}`
	)
	server, url := testnats.Start(t)
	owner, err := ConnectOwningStream([]string{url}, answered(t, WithName(t.Name()+"-owner"), WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect owning the stream: %v", err)
	}
	t.Cleanup(owner.Close)
	numbers := map[string]uint64{}
	for _, body := range []string{readable, removed, damaged, `{"is":"last"}`} {
		ack, err := owner.JS().Publish(subject, []byte(body))
		if err != nil {
			t.Fatalf("store %s: %v", body, err)
		}
		numbers[body] = ack.Sequence
	}
	server.FlipStored(t, Stream, []byte(damaged))
	if err := owner.JS().DeleteMsg(Stream, numbers[removed]); err != nil {
		t.Fatalf("remove the message at %d: %v", numbers[removed], err)
	}

	ctx := testwait.Context(t)
	fake := clocktest.New(time.Now())
	relay := testnats.StartUnansweredRelayOn(t, url, storedMessageAPI)
	client := serverClient(t, relay.URL(), WithClock(fake), WithRequestWait(storedMessageWait))
	relay.PassThenDrop(0, 1)
	unanswered := beginReads(ctx, client, numbers[readable], numbers[readable])
	testwait.Until(t, "the read in its turn to go out", func() (int, bool) {
		sent := relay.Sent()
		return sent, sent == 1
	})
	end := fake.Now().Add(storedMessageWait)
	fake.AwaitArmedAt(t, "the end of the read's wait", end)
	fake.Set(end)
	if err := testwait.Receive(t, "the end of the read that got no answer", unanswered); !errors.Is(err, ErrStoredReadUnanswered) {
		t.Fatalf("the read that got no answer ended with %v, want %v", err, ErrStoredReadUnanswered)
	}
	requireHeld := func(when string) {
		t.Helper()
		if _, err := client.StoredMessageAtInTurn(ctx, numbers[readable]); !errors.Is(err, ErrStoredReadsHeld) {
			t.Fatalf("%s a read in its turn ended with %v, want %v", when, err, ErrStoredReadsHeld)
		}
	}

	requireHeld("before the reads outside the gate")
	if stored, err := client.StoredMessageAt(ctx, subject, numbers[readable]); err != nil || stored.Sequence != numbers[readable] || string(stored.Data) != readable {
		t.Errorf("the read of the readable message = %+v, %v; want %s at %d", stored, err, readable, numbers[readable])
	}
	if stored, err := client.StoredMessageAt(ctx, subject, numbers[removed]); !errors.Is(err, nats.ErrMsgNotFound) {
		t.Errorf("the read of the removed message = %+v, %v; want %v", stored, err, nats.ErrMsgNotFound)
	}
	if stored, err := client.StoredMessageAt(ctx, subject, numbers[damaged]); !errors.Is(err, ErrUnreadableSubject) || errors.Is(err, nats.ErrMsgNotFound) {
		t.Errorf("the read of the damaged message = %+v, %v; want %v alone", stored, err, ErrUnreadableSubject)
	}
	requireHeld("after them")
}

func TestThePositionOfASessionWithNoConsumerWaitsItsTurnAmongTheReadsByNumber(t *testing.T) {
	t.Parallel()
	const stopped, floor = "ses_gate_stopped", uint64(42)
	ctx := testwait.Context(t)
	owner, err := ConnectOwningStream([]string{testnats.URL(t)}, answered(t, WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect owning the stream: %v", err)
	}
	t.Cleanup(owner.Close)
	stream, err := owner.ExpiryStream(ctx)
	if err != nil {
		t.Fatalf("read the stream's identity: %v", err)
	}
	client, requests := readsInHand(t)
	ended := beginReads(ctx, client, 1, StoredReadsAtOnce)
	var open []*nats.Msg
	for range StoredReadsAtOnce {
		open = append(open, testwait.Receive(t, "a read by number", requests))
	}
	type position struct {
		read SessionFloor
		err  error
	}
	read := make(chan position, 1)
	go func() {
		floor, err := client.SessionReadFloorInTurn(ctx, stopped)
		read <- position{read: floor, err: err}
	}()
	testwait.Quiet(t, "a fifth request beside four reads by number", requests, time.Second,
		"the position waits for a place for as long as the four are open, and no state says that it will go on waiting")
	answerRead(t, open[0])
	fifth := testwait.Receive(t, "the read of the resume record once the server answered one of the four", requests)
	var asked lastStoredMessageRequest
	if err := json.Unmarshal(fifth.Data, &asked); err != nil || asked.LastFor != SessionResumeSubject(stopped) {
		t.Fatalf("the fifth request asks %s, want the newest message on %s: %v", fifth.Data, SessionResumeSubject(stopped), err)
	}
	record, err := json.Marshal(SessionResumeRecord{Floor: floor, StreamID: stream.StreamID})
	if err != nil {
		t.Fatalf("encode the resume record: %v", err)
	}
	answer, err := json.Marshal(map[string]any{"message": map[string]any{"subject": asked.LastFor, "seq": 7, "data": record}})
	if err != nil {
		t.Fatalf("encode the server's answer: %v", err)
	}
	if err := fifth.Respond(answer); err != nil {
		t.Fatalf("answer the read of the resume record: %v", err)
	}
	if got := testwait.Receive(t, "the position", read); got != (position{read: SessionFloor{Floor: floor, Known: true}}) {
		t.Errorf("the position of the stopped session is %+v, want its resume record's floor %d", got, floor)
	}
	for _, request := range open[1:] {
		answerRead(t, request)
	}
	for range StoredReadsAtOnce {
		if err := testwait.Receive(t, "a read's end", ended); err != nil {
			t.Errorf("a read that the server answered: %v", err)
		}
	}
}

func TestAReadSentBeforeTheReadsResumeHoldsNoneAfterIt(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	client, requests := readsInHand(t, WithClock(fake), WithRequestWait(storedMessageWait))
	ctx := testwait.Context(t)
	began, turn := fake.Now(), fake.Now().Add(storedReadStep)
	first := beginReads(ctx, client, 1, 1)
	testwait.Receive(t, "the first read by number", requests)
	second := beginReads(ctx, client, 2, 2)
	fake.AwaitArmedAt(t, "the second read's turn", turn)
	fake.Set(turn)
	testwait.Receive(t, "the second read by number", requests)
	fake.Set(began.Add(storedMessageWait))
	if err := testwait.Receive(t, "the end of the first read", first); !errors.Is(err, ErrStoredReadUnanswered) {
		t.Fatalf("the first read, which got no answer, ended with %v, want %v", err, ErrStoredReadUnanswered)
	}
	client.ResumeStoredReads()
	fake.Set(turn.Add(storedMessageWait))
	if err := testwait.Receive(t, "the end of the second read", second); !errors.Is(err, ErrStoredReadUnanswered) {
		t.Fatalf("the second read, which got no answer, ended with %v, want %v", err, ErrStoredReadUnanswered)
	}
	resumed := beginReads(ctx, client, 3, 3)
	select {
	case request := <-requests:
		answerRead(t, request)
	case err := <-resumed:
		t.Fatalf("a read after the reads resumed ended unsent with %v, since one sent before got no answer", err)
	case <-ctx.Done():
		t.Fatal("a read after the reads resumed was neither sent nor refused")
	}
	if err := testwait.Receive(t, "the end of the read after the reads resumed", resumed); err != nil {
		t.Errorf("the read after the reads resumed: %v", err)
	}
}

func TestAReadHoldsTheOthersWhereTheServerMayStillWorkOnIt(t *testing.T) {
	t.Parallel()
	ended, end := context.WithCancel(context.Background())
	end()
	for _, row := range []struct {
		name string
		sent context.Context
		err  error
		want bool
	}{
		{"an answer", context.Background(), nil, false},
		{"no answer in its time", ended, context.Canceled, true},
		{"a flush that got no answer in the request's time", context.Background(), flushFailed{subject: storedMessageAPI, err: nats.ErrTimeout}, true},
		{"a connection that was lost after the request went out", context.Background(), &connectionLost{}, true},
		{"one that was lost before", context.Background(), &connectionLost{unsent: true}, false},
		{"a client that connects again", context.Background(), ErrReconnecting, false},
	} {
		if got := sentUnanswered(row.sent, row.err); got != row.want {
			t.Errorf("%s holds the other reads: %t, want %t", row.name, got, row.want)
		}
	}
}

func TestAReadThatWasSentHoldsTheOthersWhereItEndsInAReconnect(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		waits string
		flush bool
	}{
		{waits: "the server's confirmation of its send", flush: true},
		{waits: "its answer"},
	} {
		t.Run("while it waits for "+row.waits, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(time.Now())
			replies := testnats.StartReplyHold(t, testnats.URL(t))
			hold := testnats.StartHandshakeHold(t, replies.URL())
			client := serverClient(t, hold.URL(), WithClock(fake), WithRequestWait(storedMessageWait), WithStreamSubjectsRefresh(time.Hour))
			conn := client.Connection()
			ctx := testwait.Context(t)
			replies.Hold(storedMessageAPI)
			waits := make(chan struct{})
			if row.flush {
				flush := replies.HoldFlush(storedMessageAPI)
				go func() {
					<-flush.Withheld()
					close(waits)
				}()
			} else {
				begins := sync.OnceFunc(func() { close(waits) })
				client.replyWaitBegins.Store(&begins)
				t.Cleanup(func() { client.replyWaitBegins.Store(nil) })
			}
			end := fake.Now().Add(storedMessageWait)
			call := startHeldCall(func() error { return readByNumber(ctx, client, 1) })
			testwait.Receive(t, "the read to wait for "+row.waits, waits)
			fake.AwaitArmedAt(t, "the end of the read's wait", end)
			release := hold.HoldWriteLockUnfrozen(t, conn)
			fake.Set(end)
			err := answeredWhileHeld(t, conn, "a read by number that ends while it waits for "+row.waits, call)
			release()
			if !errors.Is(err, ErrStoredReadUnanswered) || errors.Is(err, ErrReconnecting) {
				t.Fatalf("a read that was sent ended with %v while nats.go held its lock, want %v and not %v, which says that it was not sent", err, ErrStoredReadUnanswered, ErrReconnecting)
			}
			if err := readByNumber(ctx, client, 2); !errors.Is(err, ErrStoredReadsHeld) {
				t.Errorf("a read after it ended with %v, want %v: the server may still work on the first", err, ErrStoredReadsHeld)
			}
		})
	}
}

func TestAReadWhoseCallerLeftKeepsItsPlaceUntilTheServerAnswers(t *testing.T) {
	t.Parallel()
	client, requests := readsInHand(t)
	leaving, leave := context.WithCancel(testwait.Context(t))
	defer leave()
	left := beginReads(leaving, client, 1, StoredReadsAtOnce)
	var open []*nats.Msg
	for range StoredReadsAtOnce {
		open = append(open, testwait.Receive(t, "a read by number", requests))
	}
	leave()
	for range StoredReadsAtOnce {
		if err := testwait.Receive(t, "the caller to leave", left); !errors.Is(err, context.Canceled) {
			t.Fatalf("a caller that left its read got %v, want %v", err, context.Canceled)
		}
	}
	next := beginReads(testwait.Context(t), client, 5, 5)
	testwait.Quiet(t, "a fifth read by number", requests, 300*time.Millisecond,
		"the server still works on the four whose callers left, and no state says that the fifth will go on waiting")
	answerRead(t, open[0])
	fifth := testwait.Receive(t, "the fifth read once the server answered one", requests)
	answerRead(t, fifth)
	if err := testwait.Receive(t, "the fifth read's end", next); err != nil {
		t.Errorf("the fifth read: %v", err)
	}
	for _, request := range open[1:] {
		answerRead(t, request)
	}
}

func TestReadsByNumberStartInEvenStepsWhateverTheNumbersHold(t *testing.T) {
	t.Parallel()
	const reads, lateEvery, late = 1_200, 100, 5 * storedReadStep
	fake := clocktest.New(time.Now())
	var behind atomic.Int64
	clk := clocktest.WithNow(fake, func() time.Time { return fake.Now().Add(time.Duration(behind.Load())) })
	owner, err := ConnectOwningStream([]string{testnats.URL(t)}, answered(t, WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect owning the stream: %v", err)
	}
	t.Cleanup(owner.Close)
	var numbers []uint64
	for i := range 3 {
		ack, err := owner.JS().Publish("notifications.agent.ses_gate", fmt.Appendf(nil, `{"n":%d}`, i))
		if err != nil {
			t.Fatalf("store message %d: %v", i, err)
		}
		numbers = append(numbers, ack.Sequence)
	}
	if err := owner.JS().DeleteMsg(Stream, numbers[1]); err != nil {
		t.Fatalf("delete the message at %d: %v", numbers[1], err)
	}
	starts := make(chan time.Time, reads)
	client := serverClient(t, testnats.URL(t), WithClock(clk), WithKeepClock(clocktest.New(fake.Now())), withBeforeRequestSend(func() { starts <- clk.Now() }))
	for len(starts) > 0 {
		<-starts
	}
	ctx := testwait.Context(t)
	asked, ended := make(chan uint64, reads), make(chan error, 2*StoredReadsAtOnce)
	for i := range reads {
		asked <- numbers[i%len(numbers)]
	}
	close(asked)
	for range 2 * StoredReadsAtOnce {
		go func() {
			var failed []error
			for number := range asked {
				if err := readByNumber(ctx, client, number); err != nil && !errors.Is(err, nats.ErrMsgNotFound) {
					failed = append(failed, err)
				}
			}
			ended <- errors.Join(failed...)
		}()
	}
	began := testwait.Receive(t, "the first read to start", starts)
	before := began
	for i := 1; i < reads; i++ {
		due, turn := fake.Now().Add(storedReadStep), before.Add(storedReadStep)
		fake.AwaitArmedWhere(t, "the next read to wait for its turn", func(armed []time.Time) bool {
			return len(starts) > 0 || slices.ContainsFunc(armed, due.Equal)
		})
		if len(starts) > 0 {
			t.Fatalf("read %d started %s after the one before it, want %s", i, (<-starts).Sub(before), storedReadStep)
		}
		if i%lateEvery == 0 {
			behind.Add(int64(late))
			turn = turn.Add(late)
		}
		fake.Set(due)
		if at := testwait.Receive(t, "the next read to start", starts); !at.Equal(turn) {
			t.Fatalf("read %d started at %s, want it at its turn %s", i, at, turn)
		}
		before = turn
	}
	for range 2 * StoredReadsAtOnce {
		if err := testwait.Receive(t, "the reads to end", ended); err != nil {
			t.Errorf("the reads of a stored and a deleted number: %v", err)
		}
	}
	if took, want := before.Sub(began), (reads-1)*storedReadStep+(reads-1)/lateEvery*late; took != want {
		t.Errorf("%d reads started over %s, want %s", reads, took, want)
	}
}
