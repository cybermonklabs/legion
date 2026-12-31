package bus_test

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type unreadableStream struct {
	client *bus.Client
	reads  *bustest.UnreadableReads
	js     natsgo.JetStreamContext
}

func newUnreadableStream(t *testing.T, options ...bus.ConnectOption) unreadableStream {
	t.Helper()
	url := testnats.URL(t)
	reads := bustest.StartUnreadableReads(t, url)
	client, err := bus.ConnectOwningStream([]string{reads.URL()}, options...)
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	direct := testnats.Connect(t, url)
	t.Cleanup(direct.Close)
	js, err := direct.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream beside the relay: %v", err)
	}
	return unreadableStream{client: client, reads: reads, js: js}
}

func unreadableSubject() string {
	return contracts.LegacyAgentSubject("ses_unreadable_" + id.New())
}

func (s unreadableStream) store(t *testing.T, subject string, messages int) []uint64 {
	t.Helper()
	stored := make([]uint64, messages)
	for i := range stored {
		ack, err := s.js.Publish(subject, []byte(`{"n":1}`), natsgo.Context(testwait.Context(t)))
		if err != nil {
			t.Fatalf("store on %s: %v", subject, err)
		}
		stored[i] = ack.Sequence
	}
	return stored
}

func (s unreadableStream) leaveAt(t *testing.T, kind bustest.ReadKind, subject string, read int) {
	t.Helper()
	seen := 0
	s.reads.Before(func(r bustest.StoredRead) {
		if r.Kind != kind || r.Subject != subject {
			return
		}
		if seen++; seen == read {
			if err := s.js.PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Subject: subject}); err != nil {
				t.Errorf("remove every message on %s before read %d: %v", subject, read, err)
			}
		}
	})
}

func readsOf(reads []bustest.StoredRead, kind bustest.ReadKind, subject string) int {
	n := 0
	for _, r := range reads {
		if r.Kind == kind && r.Subject == subject {
			n++
		}
	}
	return n
}

type storedRead struct {
	name string
	kind bustest.ReadKind
	end  bool
	read func(ctx context.Context, client *bus.Client, subject string, from uint64, since time.Time) (uint64, error)
}

var storedReads = []storedRead{
	{"NextStoredMessage", bustest.NextRead, false, func(ctx context.Context, client *bus.Client, subject string, from uint64, _ time.Time) (uint64, error) {
		stored, err := client.NextStoredMessage(ctx, subject, from)
		return stored.Sequence, err
	}},
	{"FirstStoredMessageSince", bustest.SinceRead, false, func(ctx context.Context, client *bus.Client, subject string, _ uint64, since time.Time) (uint64, error) {
		stored, err := client.FirstStoredMessageSince(ctx, subject, since)
		return stored.Sequence, err
	}},
	{"LastStoredMessage", bustest.LastRead, false, func(ctx context.Context, client *bus.Client, subject string, _ uint64, _ time.Time) (uint64, error) {
		stored, err := client.LastStoredMessage(ctx, subject)
		return stored.Sequence, err
	}},
	{"LastStoredSequence", bustest.LastRead, true, func(ctx context.Context, client *bus.Client, subject string, _ uint64, _ time.Time) (uint64, error) {
		return client.LastStoredSequence(ctx, subject)
	}},
}

var storedSubjectsRead = storedRead{"StoredSubjects", bustest.LastRead, true, func(ctx context.Context, client *bus.Client, subject string, _ uint64, _ time.Time) (uint64, error) {
	subjects, end, err := client.StoredSubjects(ctx, subject)
	if len(subjects) == 0 {
		return 0, err
	}
	return end.Sequence, err
}}

func requireUnreadable(t *testing.T, what string, seq uint64, err error, subject string) {
	t.Helper()
	var unreadable *bus.UnreadableSubjectError
	if !errors.Is(err, bus.ErrUnreadableSubject) || errors.Is(err, natsgo.ErrMsgNotFound) || !errors.As(err, &unreadable) || seq != 0 {
		t.Fatalf("%s answered sequence %d, %v; want no sequence and bus.ErrUnreadableSubject, never nats.ErrMsgNotFound: the stream's leader lists a message there it does not return", what, seq, err)
	}
	if unreadable.Stream != bus.Stream || unreadable.Subject != subject {
		t.Fatalf("%s named stream %q and subject %q, want %q and %q", what, unreadable.Stream, unreadable.Subject, bus.Stream, subject)
	}
}

func TestAStoredReadTheLeaderCannotServeIsNotTheEndOfItsSubject(t *testing.T) {
	t.Parallel()
	for _, row := range storedReads {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newUnreadableStream(t)
			since := time.Now().Add(-time.Minute)
			want := func(stored []uint64) uint64 {
				if row.kind == bustest.LastRead {
					return stored[len(stored)-1]
				}
				return stored[0]
			}

			every := unreadableSubject()
			stored := s.store(t, every, 2)
			s.reads.Fail(row.kind, every, -1)
			seq, err := row.read(testwait.Context(t), s.client, every, stored[0], since)
			requireUnreadable(t, row.name+" of a subject whose every read misses", seq, err, every)
			s.reads.Heal()
			if seq, err := row.read(testwait.Context(t), s.client, every, stored[0], since); err != nil || seq != want(stored) {
				t.Fatalf("%s once the leader reads the subject again = %d, %v; want %d", row.name, seq, err, want(stored))
			}

			once := unreadableSubject()
			stored = s.store(t, once, 2)
			s.reads.Fail(row.kind, once, 1)
			if seq, err := row.read(testwait.Context(t), s.client, once, stored[0], since); err != nil || seq != want(stored) {
				t.Fatalf("%s of a subject whose first read misses = %d, %v; want %d, the message the second read finds", row.name, seq, err, want(stored))
			}
		})
	}
}

func TestAStoredReadAtTheEndOfItsSubjectAnswersTheEnd(t *testing.T) {
	t.Parallel()
	s := newUnreadableStream(t)
	ctx := testwait.Context(t)
	subject, empty := unreadableSubject(), unreadableSubject()
	last := s.store(t, subject, 1)[0]
	if _, err := s.client.NextStoredMessage(ctx, subject, last+1); !errors.Is(err, natsgo.ErrMsgNotFound) {
		t.Errorf("NextStoredMessage past the subject's last message = %v, want nats.ErrMsgNotFound", err)
	}
	if _, err := s.client.FirstStoredMessageSince(ctx, subject, time.Now().Add(time.Hour)); !errors.Is(err, natsgo.ErrMsgNotFound) {
		t.Errorf("FirstStoredMessageSince after the subject's newest message = %v, want nats.ErrMsgNotFound", err)
	}
	if _, err := s.client.NextStoredMessage(ctx, empty, 1); !errors.Is(err, natsgo.ErrMsgNotFound) {
		t.Errorf("NextStoredMessage of a subject that holds nothing = %v, want nats.ErrMsgNotFound", err)
	}
	if _, err := s.client.LastStoredMessage(ctx, empty); !errors.Is(err, natsgo.ErrMsgNotFound) {
		t.Errorf("LastStoredMessage of a subject that holds nothing = %v, want nats.ErrMsgNotFound", err)
	}
	if seq, err := s.client.LastStoredSequence(ctx, empty); err != nil || seq != 0 {
		t.Errorf("LastStoredSequence of a subject that holds nothing = %d, %v; want 0", seq, err)
	}
}

func TestAStoredReadWhoseMessagesLeaveBetweenItsReadsAnswersTheEnd(t *testing.T) {
	t.Parallel()
	for _, row := range storedReads {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newUnreadableStream(t)
			subject := unreadableSubject()
			stored := s.store(t, subject, 1)
			s.reads.Fail(row.kind, subject, -1)
			leaveAt := 2
			if row.end {
				leaveAt = 1
			}
			s.leaveAt(t, row.kind, subject, leaveAt)
			seq, err := row.read(testwait.Context(t), s.client, subject, stored[0], time.Now().Add(-time.Minute))
			if row.end {
				if err != nil || seq != 0 {
					t.Fatalf("LastStoredSequence of a subject emptied between its reads = %d, %v; want 0", seq, err)
				}
				return
			}
			if !errors.Is(err, natsgo.ErrMsgNotFound) || errors.Is(err, bus.ErrUnreadableSubject) {
				t.Fatalf("%s of a subject emptied between its reads = %d, %v; want nats.ErrMsgNotFound", row.name, seq, err)
			}
		})
	}
}

func TestAStoredReadThatCannotReadTheEndAnswersThatError(t *testing.T) {
	t.Parallel()
	for _, row := range storedReads {
		if row.kind == bustest.LastRead {
			continue
		}
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newUnreadableStream(t)
			subject := unreadableSubject()
			stored := s.store(t, subject, 1)
			s.reads.Fail(row.kind, subject, -1)
			s.reads.Fail(bustest.LastRead, subject, -1)
			seq, err := row.read(testwait.Context(t), s.client, subject, stored[0], time.Now().Add(-time.Minute))
			requireUnreadable(t, row.name+" of a subject whose end cannot be read", seq, err, subject)
			if n := readsOf(s.reads.Reads(), row.kind, subject); n != 1 {
				t.Fatalf("%s read the subject %d times; want once, since the end it would read again for could not be read", row.name, n)
			}
		})
	}
}

// An unreadable cursor must not restart the walk from every copy.
func TestAKeptLaneCursorTheLeaderCannotServeIsAnErrorNotTheZeroCursor(t *testing.T) {
	t.Parallel()
	s := newUnreadableStream(t)
	role := "unreadable-cursor-" + id.New()
	subject := bus.KeptRoleCursorSubject(role)
	if _, err := s.js.Publish(subject, []byte(`{"kept":5}`), natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("store role %s's cursor: %v", role, err)
	}
	s.reads.Fail(bustest.LastRead, subject, -1)
	read, err := s.client.ReadKeptRoleCursorAt(testwait.Context(t), role, subject)
	if !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Fatalf("ReadKeptRoleCursorAt of a cursor the leader cannot read = %+v, %v; want bus.ErrUnreadableSubject", read, err)
	}
	s.reads.Heal()
	if read, err := s.client.ReadKeptRoleCursorAt(testwait.Context(t), role, subject); err != nil || read.Cursor.Kept != 5 {
		t.Fatalf("ReadKeptRoleCursorAt once the leader reads the cursor again = %+v, %v; want kept 5", read, err)
	}
}

func TestADirectSendRecordWaitReadsTheEndOnceNearItsDeadline(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	s := newUnreadableStream(t, bus.WithClock(fake))
	const session, wait = "ses_direct_unreadable", time.Second
	message, requestKey, replyToken := uuid.NewString(), uuid.NewString(), rand.Text()
	subject := bus.DirectSendReceiptPrefix + "origin." + session + "." + message + ".1"
	s.store(t, subject, 1)
	s.reads.Fail(bustest.LastRead, subject, -1)
	ctx, cancel := fake.WithTimeout(testwait.Context(t), wait)
	defer cancel()
	end := fake.Now().Add(wait)
	var pollLeft atomic.Int64
	s.reads.Before(func(r bustest.StoredRead) {
		if r.Kind != bustest.LastRead || r.Subject != subject {
			return
		}
		if r.NoHeader {
			if left := time.Duration(pollLeft.Load()); left != 250*time.Millisecond {
				t.Errorf("the end check began with %s of the logical deadline left; want the first eligible poll at 250 ms", left)
			}
			return
		}
		pollLeft.Store(int64(end.Sub(fake.Now())))
		fake.Advance(25 * time.Millisecond)
	})
	started := time.Now()
	at, eventID, err := s.client.DirectSendReceivedAt(storedWaitDeadline{Context: ctx, clock: fake, end: end}, session, message, 1, requestKey, replyToken)
	took := time.Since(started).Round(time.Millisecond)
	if !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Fatalf("the wait for an origin record the leader lists but cannot read answered %v after %s wall time; want bus.ErrUnreadableSubject from its end read near the %s logical deadline", err, took, wait)
	}
	if !at.IsZero() || eventID != "" {
		t.Fatalf("the unreadable origin record answered %v, %q; want no handling time or event ID", at, eventID)
	}
	var polls, ends int
	lastEnd := false
	for i, r := range s.reads.Reads() {
		if r.Kind != bustest.LastRead || r.Subject != subject {
			continue
		}
		if r.NoHeader {
			ends++
		} else {
			if ends != 0 {
				t.Fatalf("read %d polled the record after %d end reads; want the unreadable end to answer at once", i, ends)
			}
			polls++
		}
		lastEnd = r.NoHeader
		if r.NoHeader && polls < 4 {
			t.Fatalf("read %d of the record, at poll %d, read the subject's end; want only single reads until 250 ms or less of the deadline is left", i, polls)
		}
	}
	if ends != 2 || polls < 4 || !lastEnd {
		t.Fatalf("the wait sent %d single reads and %d end reads of the record in %s wall time, the last an end read %t; want single reads every poll and the end read twice, near the deadline, after which the unreadable record answers at once", polls, ends, took, lastEnd)
	}
}

func TestADirectSendRecordThatLandsAfterTheWaitsEndReadIsSeen(t *testing.T) {
	t.Parallel()
	const session, wait = "ses_direct_late", 2 * time.Second
	message, requestKey, replyToken := uuid.NewString(), uuid.NewString(), rand.Text()
	origin := bus.DirectSendReceiptPrefix + "origin." + session + "." + message + ".1"
	url := testnats.URL(t)
	var endRead atomic.Bool
	infos := testnats.StartPublishRewriteRelayOn(t, url, "$JS.API.STREAM.INFO."+bus.Stream, func(data []byte) ([]byte, error) {
		var request struct {
			Filter string `json:"subjects_filter"`
		}
		if json.Unmarshal(data, &request) == nil && request.Filter == origin {
			endRead.Store(true)
		}
		return data, nil
	})
	reads := bustest.StartUnreadableReads(t, infos.URL())
	fake := clocktest.New(time.Now())
	client, err := bus.ConnectOwningStream([]string{reads.URL()}, bus.WithClock(fake))
	if err != nil {
		t.Fatalf("connect through the relays: %v", err)
	}
	t.Cleanup(client.Close)
	writer, err := bus.Connect([]string{url}, answeredToTheGiveUp(t)...)
	if err != nil {
		t.Fatalf("connect the records' writer beside the relays: %v", err)
	}
	t.Cleanup(writer.Close)
	ctx := testwait.Context(t)
	streamID, err := client.StreamID(ctx)
	if err != nil {
		t.Fatalf("read the stream's identity: %v", err)
	}
	attempt := bus.DirectSendAttempt{Session: session, Message: message, Attempt: 1}
	pub := bus.DirectSendPublication{StreamID: streamID, Sequence: 1, EventID: "event_direct_late", Epoch: bus.FirstHandlingEpochPrefix + uuid.NewString() + "." + uuid.NewString()}
	handledAt := time.Now().UTC()
	var land sync.Once
	var landing, landedAfterEndRead atomic.Bool
	landed := make(chan error, 1)
	landRecords := func(afterEndRead bool) {
		land.Do(func() {
			landing.Store(true)
			landedAfterEndRead.Store(afterEndRead)
			if err := writer.RecordDirectSendOrigin(ctx, attempt, pub); err != nil {
				landed <- err
				return
			}
			landed <- writer.RecordDirectSendHandling(ctx, attempt, pub, requestKey, replyToken, handledAt)
		})
	}
	waitCtx, cancel := fake.WithTimeout(ctx, wait)
	defer cancel()
	end := fake.Now().Add(wait)
	reads.Before(func(r bustest.StoredRead) {
		if r.Kind != bustest.LastRead || r.Subject != origin || r.NoHeader {
			return
		}
		fake.Advance(25 * time.Millisecond)
		if endRead.Load() {
			landRecords(true)
		} else if end.Sub(fake.Now()) <= 50*time.Millisecond {
			landRecords(false)
		}
	})
	at, eventID, err := client.DirectSendReceivedAt(storedWaitDeadline{Context: waitCtx, clock: fake, end: end}, session, message, 1, requestKey, replyToken)
	if !landing.Load() {
		t.Fatalf("the wait answered %v, %q, %v and sent no read of the origin record after its end read, so its records never landed; want it to go on polling to its deadline", at, eventID, err)
	}
	if writeErr := testwait.Receive(t, "the records' writes", landed); writeErr != nil {
		t.Fatalf("write the records: %v", writeErr)
	}
	if !landedAfterEndRead.Load() {
		t.Fatalf("the records landed only through the main-only near-deadline fallback, before any end read; that fallback cannot satisfy the corrective head's required after-end-read ordering")
	}
	if err != nil || !at.Equal(handledAt) || eventID != pub.EventID {
		t.Fatalf("the wait whose records landed after its end read (%t) answered %v, %q, %v; want %v and %q", landedAfterEndRead.Load(), at, eventID, err, handledAt, pub.EventID)
	}
}

type storedWaitDeadline struct {
	context.Context
	clock *clocktest.Fake
	end   time.Time
}

func (d storedWaitDeadline) Deadline() (time.Time, bool) {
	return time.Now().Add(d.end.Sub(d.clock.Now())), true
}

const unansweredReadDeadline = 20 * time.Second

func TestAStoredReadAsksAgainWhenItsRequestGoesUnanswered(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, api string
		read      func(ctx context.Context, client *bus.Client, subject string) error
	}{
		{"a stored-message get", "$JS.API.STREAM.MSG.GET." + bus.Stream, func(ctx context.Context, client *bus.Client, subject string) error {
			_, err := client.NextStoredMessage(ctx, subject, 1)
			return err
		}},
		{"a filtered stream info", "$JS.API.STREAM.INFO." + bus.Stream, func(ctx context.Context, client *bus.Client, subject string) error {
			_, err := client.LastStoredSequence(ctx, subject)
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), row.api)
			client, err := bus.ConnectOwningStream([]string{relay.URL()}, bus.WithKeepInterval(time.Hour))
			if err != nil {
				t.Fatalf("connect through the relay: %v", err)
			}
			t.Cleanup(client.Close)
			subject := unreadableSubject()
			if _, err := client.JS().Publish(subject, []byte(`{"n":1}`), natsgo.Context(testwait.Context(t))); err != nil {
				t.Fatalf("store on %s: %v", subject, err)
			}
			relay.Arm(1)
			ctx, cancel := context.WithTimeout(context.Background(), unansweredReadDeadline)
			defer cancel()
			started := time.Now()
			err = row.read(ctx, client, subject)
			if err != nil {
				t.Fatalf("the read whose first %s went unanswered answered %v after %s; want the leader's answer to the request asked again, well inside the caller's %s", row.name, err, time.Since(started).Round(time.Millisecond), unansweredReadDeadline)
			}
			if sent := relay.Sent(); sent != 2 {
				t.Fatalf("the read sent %d of %s; want 2: the one that went unanswered and the one asked again", sent, row.name)
			}
		})
	}
}

type answeredByTest struct {
	client *bus.Client
	relay  *testnats.UnansweredRelay
	server *natsgo.Conn
	clock  *clocktest.Fake
	asked  chan *natsgo.Msg
}

func startAnsweredByTest(t *testing.T) answeredByTest {
	t.Helper()
	url := testnats.URL(t)
	relay := testnats.StartUnansweredRelayOn(t, url, "$JS.API.STREAM.MSG.GET."+bus.Stream)
	a := answeredByTest{relay: relay, clock: clocktest.New(time.Now()), asked: make(chan *natsgo.Msg, 8)}
	client, err := bus.ConnectOwningStream([]string{relay.URL()}, bus.WithKeepInterval(time.Hour), bus.WithClock(a.clock))
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	a.client = client
	server := testnats.Connect(t, url)
	t.Cleanup(server.Close)
	a.server = server
	answered := "test.stored-read." + id.New()
	if _, err := server.ChanSubscribe(answered, a.asked); err != nil {
		t.Fatalf("subscribe in the server's place: %v", err)
	}
	if err := server.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the subscription in the server's place: %v", err)
	}
	relay.Misdirect(0, 1<<10, answered)
	return a
}

type storedAnswer struct {
	stored bus.StoredMessage
	err    error
}

func (a answeredByTest) start(t *testing.T, read func(ctx context.Context, subject string) (bus.StoredMessage, error)) <-chan storedAnswer {
	t.Helper()
	ctx, answers := testwait.Context(t), make(chan storedAnswer, 1)
	go func() {
		stored, err := read(ctx, unreadableSubject())
		answers <- storedAnswer{stored: stored, err: err}
	}()
	return answers
}

func answerStoredRead(t *testing.T, request *natsgo.Msg, subject string, seq uint64) {
	t.Helper()
	answer, err := json.Marshal(map[string]any{
		"type":    "io.nats.jetstream.api.v1.stream_msg_get_response",
		"message": map[string]any{"subject": subject, "seq": seq, "time": time.Unix(int64(seq), 0).UTC()},
	})
	if err != nil {
		t.Fatalf("encode the answer: %v", err)
	}
	if err := request.Respond(answer); err != nil {
		t.Fatalf("answer the read: %v", err)
	}
}

func TestAStoredReadTakesTheFirstAnswerToAnyOfItsRequests(t *testing.T) {
	t.Parallel()
	a := startAnsweredByTest(t)
	asked := a.clock.Now()
	answers := a.start(t, a.client.LastStoredMessage)
	first := testwait.Receive(t, "the read's first request", a.asked)
	a.clock.AwaitArmedAt(t, "the read's wait before it asks again", asked.Add(time.Second))
	a.clock.Advance(time.Second)
	testwait.Receive(t, "the read's second request, which is never answered", a.asked)
	answerStoredRead(t, first, "test.answered", 7)
	if got := testwait.Receive(t, "the read to take the late answer to its first request", answers); got.err != nil || got.stored.Sequence != 7 {
		t.Fatalf("the read whose first request was answered after its second went out answered sequence %d (%v), want the answer to the first, 7", got.stored.Sequence, got.err)
	}
}

func TestAStoredReadMadeDuringAnOutageIsSentOnceAfterTheReconnect(t *testing.T) {
	t.Parallel()
	a := startAnsweredByTest(t)
	a.relay.Cut()
	testwait.Until(t, "the client to read its connection down", func() (bool, bool) {
		connected := a.client.Connected()
		return connected, !connected
	})
	answers := a.start(t, a.client.LastStoredMessage)
	a.clock.AwaitArmedAt(t, "the read's wait for the reconnect", a.clock.Now().Add(bus.ReconnectRecheck))
	for range 7 {
		a.clock.Advance(bus.ReconnectRecheck)
		a.clock.AwaitArmedAt(t, "the read's wait for the reconnect a second later", a.clock.Now().Add(bus.ReconnectRecheck))
	}
	a.relay.Restore()
	answerStoredRead(t, testwait.Receive(t, "the read's request after the reconnect", a.asked), "test.answered", 7)
	if got := testwait.Receive(t, "the read to take its answer", answers); got.err != nil || got.stored.Sequence != 7 {
		t.Fatalf("the read answered sequence %d (%v), want 7", got.stored.Sequence, got.err)
	}
	if err := a.server.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the connection in the server's place: %v", err)
	}
	if again := len(a.asked); again != 0 {
		t.Fatalf("the read reached the leader %d more times after the reconnect, want once in all", again)
	}
}

func TestASearchIsNotSentAgainInTheSecondsItCanTake(t *testing.T) {
	t.Parallel()
	const slow = 5 * time.Second
	a := startAnsweredByTest(t)
	asked := a.clock.Now()
	answers := a.start(t, func(ctx context.Context, subject string) (bus.StoredMessage, error) {
		return a.client.NextStoredMessage(ctx, subject, 1)
	})
	first := testwait.Receive(t, "the search's first request", a.asked)
	a.clock.AwaitArmedAt(t, "the search's wait before it asks again", asked.Add(slow))
	a.clock.Advance(slow - time.Millisecond)
	answerStoredRead(t, first, "test.answered", 7)
	if got := testwait.Receive(t, "the search to take its answer", answers); got.err != nil || got.stored.Sequence != 7 {
		t.Fatalf("the slow search answered sequence %d (%v), want 7", got.stored.Sequence, got.err)
	}
	if again := len(a.asked); again != 0 {
		t.Fatalf("the search was sent %d more times while its first request was still to be answered, want none", again)
	}
}

func TestAStoredReadNeedsTheLeadersAuthorityBeforeAcceptingAnEnd(t *testing.T) {
	t.Parallel()
	for _, row := range append(slices.Clone(storedReads), storedSubjectsRead) {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			infos := testnats.StartUnansweredRelayOn(t, url, "$JS.API.STREAM.INFO."+bus.Stream)
			reads := bustest.StartUnreadableReads(t, infos.URL())
			client, err := bus.ConnectOwningStream([]string{reads.URL()}, bus.WithKeepInterval(time.Hour))
			if err != nil {
				t.Fatalf("connect through the end-proof relay: %v", err)
			}
			t.Cleanup(client.Close)
			responder := testnats.Connect(t, url)
			t.Cleanup(responder.Close)
			subject := unreadableSubject()
			js, err := responder.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatalf("open JetStream beside the relay: %v", err)
			}
			s := unreadableStream{client: client, reads: reads, js: js}
			stored := s.store(t, subject, 1)[0]
			var reply atomic.Pointer[[]byte]
			replySubject := "test.stored-end." + id.New()
			if _, err := responder.Subscribe(replySubject, func(request *natsgo.Msg) {
				if err := request.Respond(*reply.Load()); err != nil {
					t.Errorf("answer the filtered stream info: %v", err)
				}
			}); err != nil {
				t.Fatalf("subscribe the authority fixture: %v", err)
			}
			if err := responder.FlushWithContext(testnats.Context(t)); err != nil {
				t.Fatalf("flush the authority fixture: %v", err)
			}
			const leading = `{"name":"cluster","leader":"n1","leader_since":"2026-12-28T03:00:00Z","replicas":[{"name":"n2","current":true},{"name":"n3","current":true}]}`
			for _, authority := range []struct {
				name     string
				cluster  string
				copies   int
				replaced map[string]any
				leader   bool
			}{
				{name: "missing cluster", cluster: `null`},
				{name: "missing leader", cluster: `{"name":"cluster","replicas":[{"name":"n1","current":true},{"name":"n2","current":true}]}`},
				{name: "preferred nonleader", cluster: `{"name":"cluster","leader":"n1","replicas":[{"name":"n1","current":true},{"name":"n3","current":true}]}`},
				{name: "member with no Raft node", cluster: `{"name":"cluster","leader":"n1"}`, copies: 3},
				{name: "malformed authority", cluster: `{"leader":17}`},
				{name: "cluster leader", cluster: leading, copies: 3, leader: true},
				{name: "standalone leader", cluster: `{"name":"cluster","leader":"n1"}`, copies: 1, leader: true},
				{name: "another stream's leader", cluster: leading, copies: 3, replaced: map[string]any{"config": map[string]any{"name": "KV_envoy_sessions"}}},
				{name: "a leader naming no stream", cluster: leading, copies: 3, replaced: map[string]any{"config": nil}},
				{name: "a leader's answer of another API", cluster: leading, copies: 3, replaced: map[string]any{"type": "io.nats.jetstream.api.v1.consumer_info_response"}},
				{name: "a leader's untyped answer", cluster: leading, copies: 3, replaced: map[string]any{"type": nil}},
			} {
				for _, ending := range []struct {
					name   string
					listed bool
				}{{name: "empty"}, {name: "listed", listed: true}} {
					t.Run(authority.name+"/"+ending.name, func(t *testing.T) {
						count, subjects := 0, map[string]int{}
						if ending.listed {
							count, subjects[subject] = 1, 1
						}
						fields := map[string]any{
							"type":    "io.nats.jetstream.api.v1.stream_info_response",
							"config":  map[string]any{"name": bus.Stream, "num_replicas": authority.copies},
							"state":   map[string]any{"messages": count, "first_seq": stored, "last_seq": stored, "subjects": subjects},
							"total":   count,
							"cluster": json.RawMessage(authority.cluster),
						}
						maps.Copy(fields, authority.replaced)
						answer, err := json.Marshal(fields)
						if err != nil {
							t.Fatalf("encode the authority fixture: %v", err)
						}
						reply.Store(&answer)
						infos.Misdirect(0, 100, replySubject)
						reads.Heal()
						if !row.end {
							reads.Fail(row.kind, subject, -1)
						}
						from, since := stored+1, time.Now().Add(time.Hour)
						seq, err := row.read(testwait.Context(t), client, subject, from, since)
						switch {
						case !authority.leader:
							if err == nil || errors.Is(err, natsgo.ErrMsgNotFound) || errors.Is(err, bus.ErrUnreadableSubject) || seq != 0 {
								t.Errorf("a read whose end came from %s answered %d, %v; want an unfinished authority read, not absence or a persistent-message miss", authority.name, seq, err)
							}
						case row.end:
							want := uint64(0)
							if ending.listed {
								want = stored
							}
							if err != nil || seq != want {
								t.Errorf("the leader's end answered %d, %v; want %d", seq, err, want)
							}
						case ending.listed && row.kind == bustest.LastRead:
							requireUnreadable(t, row.name, seq, err, subject)
						default:
							if !errors.Is(err, natsgo.ErrMsgNotFound) || seq != 0 {
								t.Errorf("the leader's real end answered %d, %v; want nats.ErrMsgNotFound", seq, err)
							}
						}
						if infos.Sent() == 0 {
							t.Error("the read never requested its end proof")
						}
					})
				}
			}
		})
	}
}

func TestATimeReadDoesNotTakeAMissingNewestTimestampForTheEnd(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	gets := testnats.StartUnansweredRelayOn(t, url, "$JS.API.STREAM.MSG.GET."+bus.Stream)
	reads := bustest.StartUnreadableReads(t, gets.URL())
	reader, err := bus.ConnectOwningStream([]string{reads.URL()}, bus.WithKeepInterval(time.Hour))
	if err != nil {
		t.Fatalf("connect the time reader through its miss relay: %v", err)
	}
	t.Cleanup(reader.Close)
	direct := testnats.Connect(t, url)
	t.Cleanup(direct.Close)
	js, err := direct.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream beside the relay: %v", err)
	}
	s := unreadableStream{client: reader, reads: reads, js: js}
	subject := unreadableSubject()
	stored := s.store(t, subject, 1)[0]
	replySubject := "test.stored-time." + id.New()
	answer, err := json.Marshal(map[string]any{
		"type":    "io.nats.jetstream.api.v1.stream_msg_get_response",
		"message": map[string]any{"subject": subject, "seq": stored},
	})
	if err != nil {
		t.Fatalf("encode the timestamp fixture: %v", err)
	}
	if _, err := direct.Subscribe(replySubject, func(request *natsgo.Msg) {
		if err := request.Respond(answer); err != nil {
			t.Errorf("answer the newest-message read: %v", err)
		}
	}); err != nil {
		t.Fatalf("subscribe the timestamp fixture: %v", err)
	}
	if err := direct.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the timestamp fixture: %v", err)
	}
	reads.Fail(bustest.SinceRead, subject, -1)
	gets.Misdirect(1, 1, replySubject)
	_, err = reader.FirstStoredMessageSince(testwait.Context(t), subject, time.Now().Add(-time.Minute))
	if err == nil || errors.Is(err, natsgo.ErrMsgNotFound) || errors.Is(err, bus.ErrUnreadableSubject) {
		t.Errorf("a newest message with no timestamp proved a time-read end: %v; want a malformed-proof error", err)
	}
	gets.Misdirect(0, 0, "")
	_, err = reader.FirstStoredMessageSince(testwait.Context(t), subject, time.Now().Add(-time.Minute))
	requireUnreadable(t, "the same read with the real newest timestamp", 0, err, subject)
}

func TestAStoredReadTakesNoOtherSubjectsNewestMessageForItsEnd(t *testing.T) {
	t.Parallel()
	for _, row := range storedReads {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			gets := testnats.StartUnansweredRelayOn(t, url, "$JS.API.STREAM.MSG.GET."+bus.Stream)
			reads := bustest.StartUnreadableReads(t, gets.URL())
			client, err := bus.ConnectOwningStream([]string{reads.URL()}, bus.WithKeepInterval(time.Hour))
			if err != nil {
				t.Fatalf("connect through the newest-message relay: %v", err)
			}
			t.Cleanup(client.Close)
			direct := testnats.Connect(t, url)
			t.Cleanup(direct.Close)
			js, err := direct.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatalf("open JetStream beside the relay: %v", err)
			}
			s := unreadableStream{client: client, reads: reads, js: js}
			lanes, lane, other := bus.KeptTopicPrefix+">", bus.KeptRoleSubject("end-subject"), unreadableSubject()
			stored := s.store(t, lane, 1)[0]
			s.store(t, other, 1)
			newestOf := func(asked string) []byte {
				t.Helper()
				request, err := json.Marshal(map[string]any{"last_by_subj": asked, "no_hdr": true})
				if err != nil {
					t.Fatalf("encode the newest-message read of %s: %v", asked, err)
				}
				answer, err := direct.RequestWithContext(testwait.Context(t), "$JS.API.STREAM.MSG.GET."+bus.Stream, request)
				if err != nil {
					t.Fatalf("read the server's newest message of %s: %v", asked, err)
				}
				return answer.Data
			}
			var reply atomic.Pointer[[]byte]
			var answered atomic.Int64
			replySubject := "test.stored-end-subject." + id.New()
			if _, err := direct.Subscribe(replySubject, func(request *natsgo.Msg) {
				answered.Add(1)
				if err := request.Respond(*reply.Load()); err != nil {
					t.Errorf("answer the newest-message read: %v", err)
				}
			}); err != nil {
				t.Fatalf("subscribe the newest-message fixture: %v", err)
			}
			if err := direct.FlushWithContext(testnats.Context(t)); err != nil {
				t.Fatalf("flush the newest-message fixture: %v", err)
			}
			for _, newest := range []struct {
				name   string
				answer []byte
				own    bool
			}{
				{name: "another subject's newest message", answer: newestOf(other)},
				{name: "the newest message under the asked pattern", answer: newestOf(lanes), own: true},
			} {
				t.Run(newest.name, func(t *testing.T) {
					reply.Store(&newest.answer)
					reads.Heal()
					before := 1
					switch {
					case row.end:
						before = 0
					case row.kind == bustest.LastRead:
						reads.Fail(bustest.LastRead, lanes, 1)
					}
					gets.Misdirect(before, 1, replySubject)
					asked := answered.Load()
					seq, err := row.read(testwait.Context(t), client, lanes, stored+1, time.Now().Add(time.Hour))
					if answered.Load() == asked {
						t.Fatal("the read never asked for the newest message under its pattern, so the test shows nothing")
					}
					switch {
					case !newest.own:
						if err == nil || errors.Is(err, natsgo.ErrMsgNotFound) || errors.Is(err, bus.ErrUnreadableSubject) || seq != 0 {
							t.Errorf("a read whose end read answered the newest message of %s answered %d, %v; want an error: that message neither ends %s nor lists a message under it", other, seq, err, lanes)
						}
					case row.kind == bustest.LastRead:
						if err != nil || seq != stored {
							t.Errorf("the read given the newest message under %s answered %d, %v; want %d", lanes, seq, err, stored)
						}
					default:
						if !errors.Is(err, natsgo.ErrMsgNotFound) || seq != 0 {
							t.Errorf("the read past the newest message under %s answered %d, %v; want nats.ErrMsgNotFound", lanes, seq, err)
						}
					}
				})
			}
		})
	}
}

func TestEachStoredReadTheLeaderCannotServeCountsOnceOnItsWritersSeries(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	s := newUnreadableStream(t, bus.WithUnreadableSubjects(bus.RegisterUnreadableSubjects(registry), unreadableReadsWriter))
	if count, declared := unreadableReadsCounted(t, registry); !declared || count != 0 {
		t.Fatalf("at the client's start the series of writer %s is %d (declared %t); want it exported at 0", unreadableReadsWriter, count, declared)
	}
	requireCounted := func(what string, want int64) {
		t.Helper()
		if count, _ := unreadableReadsCounted(t, registry); count != want {
			t.Fatalf("after %s envoy_unreadable_subject_total{stream=%q,writer=%q} is %d, want %d", what, bus.Stream, unreadableReadsWriter, count, want)
		}
	}
	since := time.Now().Add(-time.Minute)
	var counted int64
	for _, row := range storedReads {
		subject := unreadableSubject()
		stored := s.store(t, subject, 1)
		s.reads.Fail(row.kind, subject, -1)
		_, err := row.read(testwait.Context(t), s.client, subject, stored[0], since)
		requireUnreadable(t, row.name, 0, err, subject)
		counted++
		requireCounted(row.name+" of a subject it cannot read", counted)

		once := unreadableSubject()
		stored = s.store(t, once, 1)
		s.reads.Fail(row.kind, once, 1)
		if _, err := row.read(testwait.Context(t), s.client, once, stored[0], since); err != nil {
			t.Fatalf("%s of a subject whose first read misses: %v", row.name, err)
		}
		requireCounted(row.name+" past a miss its second read cleared", counted)
	}

	subject := unreadableSubject()
	stored := s.store(t, subject, 1)
	s.reads.Fail(bustest.NextRead, subject, -1)
	s.reads.Fail(bustest.LastRead, subject, -1)
	_, err := s.client.NextStoredMessage(testwait.Context(t), subject, stored[0])
	requireUnreadable(t, "NextStoredMessage of a subject whose end cannot be read", 0, err, subject)
	requireCounted("NextStoredMessage of a subject whose end cannot be read", counted+1)

	if _, err := s.client.NextStoredMessage(testwait.Context(t), unreadableSubject(), 1); err == nil {
		t.Fatal("NextStoredMessage of a subject that holds nothing found a message")
	}
	requireCounted("NextStoredMessage at a subject's real end", counted+1)
}

func TestAReadByItsSequenceTellsARemovedMessageFromADamagedOne(t *testing.T) {
	t.Parallel()
	server, url := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{url})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	ctx := testwait.Context(t)
	subject := unreadableSubject()
	const soundBody, damagedBody = `{"is":"sound"}`, `{"is":"damaged"}`
	store := func(body string) uint64 {
		t.Helper()
		ack, err := client.JS().Publish(subject, []byte(body), natsgo.Context(ctx))
		if err != nil {
			t.Fatalf("store %s: %v", body, err)
		}
		return ack.Sequence
	}
	sound, removed, damaged, last := store(soundBody), store(`{"is":"removed"}`), store(damagedBody), store(`{"is":"last"}`)
	requireStored := func(when string, seq uint64, body string) {
		t.Helper()
		if stored, err := client.StoredMessageAt(ctx, subject, seq); err != nil || stored.Sequence != seq || stored.Subject != subject || string(stored.Data) != body {
			t.Fatalf("%s the read at %d = %+v, %v; want %s on %s", when, seq, stored, err, body, subject)
		}
	}
	requireDamaged := func(when string) {
		t.Helper()
		stored, err := client.StoredMessageAt(ctx, subject, damaged)
		if !errors.Is(err, bus.ErrUnreadableSubject) || errors.Is(err, natsgo.ErrMsgNotFound) {
			t.Fatalf("%s the read of the damaged message = %+v, %v; want bus.ErrUnreadableSubject, never nats.ErrMsgNotFound", when, stored, err)
		}
		copied, err := client.StoredCopyAt(ctx, damaged, subject)
		if !errors.Is(err, bus.ErrUnreadableSubject) || errors.Is(err, natsgo.ErrMsgNotFound) {
			t.Fatalf("%s the read of the damaged copy, which a later message on its subject hides from a search = %+v, %v; want bus.ErrUnreadableSubject, never nats.ErrMsgNotFound", when, copied, err)
		}
	}
	requireAbsent := func(what string, seq uint64) {
		t.Helper()
		if stored, err := client.StoredMessageAt(ctx, subject, seq); !errors.Is(err, natsgo.ErrMsgNotFound) {
			t.Fatalf("the read of %s = %+v, %v; want nats.ErrMsgNotFound", what, stored, err)
		}
	}
	requireStored("before any damage", damaged, damagedBody)

	server.FlipStored(t, bus.Stream, []byte(damagedBody))

	requireDamaged("with nothing removed")
	requireAbsent("a sequence past the stream's last", last+1)
	if err := client.JS().DeleteMsg(bus.Stream, removed, natsgo.Context(ctx)); err != nil {
		t.Fatalf("remove the message at %d: %v", removed, err)
	}
	requireDamaged("with a message removed beside it")
	requireAbsent("the removed message", removed)
	if copied, err := client.StoredCopyAt(ctx, removed, subject); !errors.Is(err, natsgo.ErrMsgNotFound) {
		t.Fatalf("the read of the removed copy, with later messages on its subject = %+v, %v; want nats.ErrMsgNotFound", copied, err)
	}
	requireStored("beside the damage", sound, soundBody)
}

func TestAMessageOneCopyCannotReadIsReadOnceAnotherCopyLeads(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	client, err := bus.ConnectOwningStream(cluster.URLs(), bus.WithReplicas(3))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	ctx := testwait.Context(t)
	subject := unreadableSubject()
	const body = `{"is":"damaged on one copy"}`
	const whole, damaged = 0, 2
	var seqs []uint64
	for _, data := range []string{body, `{"is":"last"}`} {
		ack, err := client.JS().Publish(subject, []byte(data), natsgo.Context(ctx))
		if err != nil {
			t.Fatalf("store %s: %v", data, err)
		}
		seqs = append(seqs, ack.Sequence)
	}
	cluster.AwaitStreamStored(t, "$G", bus.Stream, 3, seqs[1])
	cluster.Servers[damaged].FlipStored(t, bus.Stream, []byte(body))
	cluster.AwaitReady(t)
	cluster.AwaitStreamStored(t, "$G", bus.Stream, 3, seqs[1])

	cluster.MoveStreamLeader(t, bus.Stream, damaged)
	if stored, err := client.StoredMessageAt(ctx, subject, seqs[0]); !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Fatalf("the read while the damaged copy leads = %+v, %v; want bus.ErrUnreadableSubject", stored, err)
	}
	cluster.MoveStreamLeader(t, bus.Stream, whole)
	if stored, err := client.StoredMessageAt(ctx, subject, seqs[0]); err != nil || string(stored.Data) != body {
		t.Fatalf("the read once a whole copy leads = %+v, %v; want %s", stored, err, body)
	}
}

func TestARepeatedPublishReadsItsHeldEnvelopeWithoutASearch(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		subject, key string
		remove       bool
		unreadable   bool
		fails        bool
		as           error
	}{
		{name: "the message stands"},
		{name: "the message left", remove: true, fails: true, as: natsgo.ErrMsgNotFound},
		{name: "the message cannot be read", unreadable: true, fails: true, as: bus.ErrUnreadableSubject},
		{name: "the message has another key", key: "github.another-delivery", fails: true},
		{name: "the message is on another subject", subject: "notifications.github.example.repo.pr.2", fails: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			registry := metrics.New()
			s := newUnreadableStream(t, bus.WithUnreadableSubjects(bus.RegisterUnreadableSubjects(registry), unreadableReadsWriter))
			ctx := testwait.Context(t)
			delivery := uuid.NewString()
			original := contracts.Envelope{
				EventID: "first", TraceID: "trace-first", Source: "github", SourceEventID: delivery,
				Topic: "notifications.github.example.repo.pr.1", DedupeKey: "github." + delivery,
				IssuedAt: 1, PayloadSummary: "the first attempt", GithubBody: `{"body":"first"}`,
			}
			stored := original
			stored.DedupeKey = cmp.Or(row.key, stored.DedupeKey)
			data, err := json.Marshal(stored)
			if err != nil {
				t.Fatal(err)
			}
			ack, err := s.js.PublishMsg(&natsgo.Msg{Subject: cmp.Or(row.subject, original.Topic), Data: data,
				Header: natsgo.Header{natsgo.MsgIdHdr: []string{bus.StoredMsgID(original)}}}, natsgo.Context(ctx))
			if err != nil {
				t.Fatalf("store the first attempt: %v", err)
			}
			s.store(t, original.Topic, 1)
			if row.remove {
				if err := s.js.DeleteMsg(bus.Stream, ack.Sequence, natsgo.Context(ctx)); err != nil {
					t.Fatalf("remove the first attempt: %v", err)
				}
			}
			var unreadable int64
			if row.unreadable {
				s.reads.FailAt(ack.Sequence, -1)
				unreadable = 1
			}
			repeated := original
			repeated.EventID, repeated.TraceID, repeated.IssuedAt = "retry", "trace-retry", 2
			repeated.PayloadSummary, repeated.GithubBody = "the later attempt", `{"body":"retry"}`
			duplicates := 0
			held, err := s.client.PublishHeldWithin(ctx, repeated, func(subject string, duplicate, _ bool) {
				if subject != original.Topic || !duplicate {
					t.Errorf("the repeated publish reported subject %q, duplicate %t; want %q, true", subject, duplicate, original.Topic)
				}
				duplicates++
			})
			if duplicates != 1 {
				t.Fatalf("the repeated publish reported %d verdicts, want one", duplicates)
			}
			if row.fails {
				if err == nil || row.as != nil && !errors.Is(err, row.as) || errors.Is(err, bus.ErrRefused) || held.EventID != "" {
					t.Errorf("the repeated publish answered %+v, %v; want no envelope and an error that is %v and no refusal", held, err, row.as)
				}
			} else if err != nil || held.EventID != original.EventID || held.TraceID != original.TraceID ||
				held.IssuedAt != original.IssuedAt || held.DedupeKey != original.DedupeKey ||
				held.PayloadSummary != original.PayloadSummary || held.GithubBody != original.GithubBody {
				t.Errorf("the repeated publish answered %+v, %v; want the first attempt %+v", held, err, original)
			}
			if counted, _ := unreadableReadsCounted(t, registry); counted != unreadable {
				t.Errorf("the repeated publish counted %d unreadable messages, want %d", counted, unreadable)
			}
			s.reads.RequireNoSearch(t)
		})
	}
}

func TestAReadByItsSequenceRefusesAnotherSequencesMessage(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	relay := testnats.StartPublishRewriteRelayOn(t, url, "$JS.API.STREAM.MSG.GET."+bus.Stream, func(request []byte) ([]byte, error) {
		var asked struct {
			Seq uint64 `json:"seq"`
		}
		if err := json.Unmarshal(request, &asked); err != nil {
			return nil, err
		}
		asked.Seq++
		return json.Marshal(asked)
	})
	client, err := bus.ConnectOwningStream([]string{relay.URL()})
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	subject := unreadableSubject()
	ctx := testwait.Context(t)
	var seqs []uint64
	for range 2 {
		ack, err := client.JS().Publish(subject, []byte("{}"), natsgo.Context(ctx))
		if err != nil {
			t.Fatalf("store on %s: %v", subject, err)
		}
		seqs = append(seqs, ack.Sequence)
	}
	stored, err := client.StoredMessageAt(ctx, subject, seqs[0])
	if err == nil || errors.Is(err, natsgo.ErrMsgNotFound) || errors.Is(err, bus.ErrUnreadableSubject) || stored.Sequence != 0 {
		t.Fatalf("the read at %d answered with the message at %d = %+v, %v; want an error that says neither absent nor unreadable", seqs[0], seqs[1], stored, err)
	}
}

func TestAReadByItsSequenceTakesTheMessageItsSecondReadFinds(t *testing.T) {
	t.Parallel()
	s := newUnreadableStream(t)
	subject := unreadableSubject()
	seq := s.store(t, subject, 1)[0]
	s.reads.Fail(bustest.SequenceRead, "", 1)
	if stored, err := s.client.StoredMessageAt(testwait.Context(t), subject, seq); err != nil || stored.Sequence != seq || stored.Subject != subject {
		t.Fatalf("the read at %d whose first request misses = %+v, %v; want the message on %s", seq, stored, err, subject)
	}
}

func TestAMissAtASequenceIsJudgedByTheLeadersState(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	infos := testnats.StartUnansweredRelayOn(t, url, "$JS.API.STREAM.INFO."+bus.Stream)
	reads := bustest.StartUnreadableReads(t, infos.URL())
	logs, registry := &loggedLines{}, metrics.New()
	client, err := bus.ConnectOwningStream([]string{reads.URL()}, bus.WithKeepInterval(time.Hour),
		bus.WithLogger(slog.New(slog.NewJSONHandler(logs, nil))),
		bus.WithUnreadableSubjects(bus.RegisterUnreadableSubjects(registry), unreadableReadsWriter))
	if err != nil {
		t.Fatalf("connect through the relays: %v", err)
	}
	t.Cleanup(client.Close)
	responder := testnats.Connect(t, url)
	type streamState struct {
		First      uint64   `json:"first_seq"`
		Last       uint64   `json:"last_seq"`
		NumDeleted int      `json:"num_deleted,omitempty"`
		Deleted    []uint64 `json:"deleted,omitempty"`
	}
	type streamConfig struct {
		Name   string `json:"name"`
		Copies int    `json:"num_replicas"`
	}
	type streamInfo struct {
		Type    string          `json:"type"`
<<<<<<< d47036b4360f008cd309d9eec8f331be75150d47
		Config  json.RawMessage `json:"config"`
=======
		Config  streamConfig    `json:"config"`
>>>>>>> cf492d3c6eb9463af860d809f6939ca0bd8cf4a0
		State   *streamState    `json:"state"`
		Cluster json.RawMessage `json:"cluster"`
		listed  *streamState
	}
	var answers atomic.Pointer[streamInfo]
	var listed atomic.Bool
	replySubject := "test.stored-at." + id.New()
	if _, err := responder.Subscribe(replySubject, func(request *natsgo.Msg) {
		var asked struct {
			Deleted bool `json:"deleted_details"`
		}
		if len(request.Data) > 0 {
			if err := json.Unmarshal(request.Data, &asked); err != nil {
				t.Errorf("decode the state's request %q: %v", request.Data, err)
			}
		}
		answer := *answers.Load()
		switch {
		case asked.Deleted:
			listed.Store(true)
			answer.State = cmp.Or(answer.listed, answer.State)
		case answer.State != nil:
			unlisted := *answer.State
			unlisted.Deleted = nil
			answer.State = &unlisted
		}
		data, err := json.Marshal(answer)
		if err != nil {
			t.Errorf("encode the state: %v", err)
		}
		if err := request.Respond(data); err != nil {
			t.Errorf("answer the state: %v", err)
		}
	}); err != nil {
		t.Fatalf("subscribe in the leader's place: %v", err)
	}
	if err := responder.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the subscription in the leader's place: %v", err)
	}
	store := func(want uint64) {
		t.Helper()
		js, err := responder.JetStream()
		if err != nil {
			t.Fatalf("open JetStream in the leader's place: %v", err)
		}
		stored, err := js.Publish(unreadableSubject(), []byte("{}"), natsgo.Context(testwait.Context(t)))
		if err != nil || stored.Sequence != want {
			t.Fatalf("store the first message the server can read: %+v, %v; want it at %d", stored, err, want)
		}
	}
	startAt := func(t *testing.T, first uint64) {
		t.Helper()
		js, err := responder.JetStream()
		if err != nil {
			t.Fatalf("open JetStream in the leader's place: %v", err)
		}
		if err := js.PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: first}, natsgo.Context(testwait.Context(t))); err != nil {
			t.Fatalf("drop every message below %d: %v", first, err)
		}
		store(first)
	}
	store(1)
	infos.Misdirect(0, 1<<10, replySubject)

	const asked, role = 50, "stored-at-role"
	const lanes = bus.KeptTopicPrefix + ">"
	const leader = `{"name":"cluster","leader":"n1","leader_since":"2026-12-28T03:00:00Z","replicas":[{"name":"n2","current":true},{"name":"n3","current":true}]}`
	unfinished := errors.New("neither an absent message nor an unreadable one")
	for _, row := range []struct {
		name    string
		cluster string
		state   streamState
		want    error
		lists   bool
		setup   func(t *testing.T)
		answer  func(info *streamInfo)
	}{
		{"no leader is named", `{"name":"cluster","leader_since":"2026-12-28T03:00:00Z","replicas":[{"name":"n1","current":true},{"name":"n2","current":true}]}`, streamState{First: 60, Last: 100}, unfinished, false, nil, nil},
		{"another copy than the leader answers", `{"name":"cluster","leader":"n1","leader_since":"2026-12-28T03:00:00Z","replicas":[{"name":"n1","current":true},{"name":"n2","current":true}]}`, streamState{First: 60, Last: 100}, unfinished, false, nil, nil},
		{"a member that names itself answers, with no term as the leader", `{"name":"cluster","leader":"n1"}`, streamState{}, unfinished, false, nil, nil},
		{"the stream starts after it", leader, streamState{First: asked + 1, Last: 100, NumDeleted: 1, Deleted: []uint64{70}}, natsgo.ErrMsgNotFound, false, nil, nil},
		{"the stream ends before it", leader, streamState{First: 1, Last: asked - 1, NumDeleted: 1, Deleted: []uint64{40}}, natsgo.ErrMsgNotFound, false, nil, nil},
		{"the stream's start passes it between the two answers", leader, streamState{First: 1, Last: 100, NumDeleted: 1, Deleted: []uint64{70}}, natsgo.ErrMsgNotFound, true, nil, func(info *streamInfo) {
			info.listed = &streamState{First: asked + 1, Last: 100, NumDeleted: 1, Deleted: []uint64{70}}
		}},
		{"the answer holds no state", leader, streamState{}, unfinished, false, nil, func(info *streamInfo) { info.State = nil }},
		{"nothing is removed from inside the stream", leader, streamState{First: 1, Last: asked}, bus.ErrUnreadableSubject, false, nil, nil},
		{"it is among the removed ones", leader, streamState{First: 1, Last: 100, NumDeleted: 3, Deleted: []uint64{40, asked, 60}}, natsgo.ErrMsgNotFound, true, nil, nil},
		{"others are removed", leader, streamState{First: 1, Last: 100, NumDeleted: 2, Deleted: []uint64{asked - 1, asked + 1}}, bus.ErrUnreadableSubject, true, nil, nil},
		{"as many are removed as one list takes", leader, streamState{First: 1, Last: 1 << 40, NumDeleted: bus.ListedDeletedMax, Deleted: []uint64{asked}}, natsgo.ErrMsgNotFound, true, nil, nil},
		{"more are removed than one list takes", leader, streamState{First: 1, Last: 1 << 40, NumDeleted: bus.ListedDeletedMax + 1, Deleted: []uint64{asked}}, bus.ErrUnreadableSubject, false, nil, nil},
		{"more are removed, and it is the first message the server can read", leader, streamState{First: 1, Last: 1 << 40, NumDeleted: bus.ListedDeletedMax + 1}, bus.ErrUnreadableSubject, false, func(t *testing.T) {
			startAt(t, asked)
			reads.FailAt(asked, -1)
		}, nil},
		{"more are removed, and the first message the server can read lies past it", leader, streamState{First: 1, Last: 1 << 40, NumDeleted: bus.ListedDeletedMax + 1}, natsgo.ErrMsgNotFound, false, func(t *testing.T) { startAt(t, asked+1) }, nil},
		{"more are removed, and it is the stream's first", leader, streamState{First: asked, Last: 1 << 40, NumDeleted: bus.ListedDeletedMax + 1}, bus.ErrUnreadableSubject, false, nil, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.setup != nil {
				row.setup(t)
			}
<<<<<<< d47036b4360f008cd309d9eec8f331be75150d47
			info := &streamInfo{Type: "io.nats.jetstream.api.v1.stream_info_response", Config: json.RawMessage(`{"name":"` + bus.Stream + `"}`),
=======
			info := &streamInfo{Type: "io.nats.jetstream.api.v1.stream_info_response", Config: streamConfig{Name: bus.Stream, Copies: 3},
>>>>>>> cf492d3c6eb9463af860d809f6939ca0bd8cf4a0
				State: &row.state, Cluster: json.RawMessage(row.cluster)}
			if row.answer != nil {
				row.answer(info)
			}
			answers.Store(info)
			listed.Store(false)
			lines, counted := len(logs.unreadable(t)), bus.UnreadableCount(t, registry, bus.Stream, unreadableReadsWriter)
			stored, err := client.StoredMessageAt(bus.WithStoredReadOwner(testwait.Context(t), bus.KeptRoleReadOwner, role), lanes, asked)
			absent, unreadable := errors.Is(err, natsgo.ErrMsgNotFound), errors.Is(err, bus.ErrUnreadableSubject)
			if err == nil || absent != errors.Is(row.want, natsgo.ErrMsgNotFound) || unreadable != errors.Is(row.want, bus.ErrUnreadableSubject) {
				t.Fatalf("a miss at %d = %+v, %v; want %v", asked, stored, err, row.want)
			}
			if listed.Load() != row.lists {
				t.Errorf("the miss asked for the list of removed messages %t; want %t", listed.Load(), row.lists)
			}
			logged, count := logs.unreadable(t)[lines:], bus.UnreadableCount(t, registry, bus.Stream, unreadableReadsWriter)-counted
			if !unreadable {
				if len(logged) != 0 || count != 0 {
					t.Errorf("the miss logged %+v and counted %d unreadable reads; want neither", logged, count)
				}
				return
			}
			want := unreadableLine{Level: "ERROR", Stream: bus.Stream, Subject: lanes, Kind: "kept role lane", Role: role,
				Read: "sequence", Sequence: asked, Writer: unreadableReadsWriter}
			if len(logged) != 1 || logged[0] != want || count != 1 {
				t.Errorf("the unreadable message logged %+v and counted %d; want one line and one count:\n%+v", logged, count, want)
			}
		})
	}
}
