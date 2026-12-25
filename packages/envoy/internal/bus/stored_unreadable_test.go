package bus_test

import (
	"context"
	"crypto/rand"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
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
	last bool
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
	{"LastStoredMessage", bustest.LastRead, true, func(ctx context.Context, client *bus.Client, subject string, _ uint64, _ time.Time) (uint64, error) {
		stored, err := client.LastStoredMessage(ctx, subject)
		return stored.Sequence, err
	}},
	{"LastStoredSequence", bustest.LastRead, true, func(ctx context.Context, client *bus.Client, subject string, _ uint64, _ time.Time) (uint64, error) {
		return client.LastStoredSequence(ctx, subject)
	}},
}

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

// A stored-message read the stream's leader answers "no message found" while it lists a message
// the read asks for, as it answers when it cannot open the storage block holding that message, is
// not the end of the subject: the read asks the leader for the subject's end and reads once more,
// answers the message where the second read finds it, and answers bus.ErrUnreadableSubject where
// it does not.
func TestAStoredReadTheLeaderCannotServeIsNotTheEndOfItsSubject(t *testing.T) {
	t.Parallel()
	for _, row := range storedReads {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newUnreadableStream(t)
			since := time.Now().Add(-time.Minute)
			want := func(stored []uint64) uint64 {
				if row.last {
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

// At the real end of a subject every read answers it as the end: a read past the last message,
// from after the newest one's time, or of a subject that holds nothing.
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

// A subject whose messages leave between the reads, as a message whose age ran out leaves, ends
// there: the leader's end, read after the miss, no longer lists them.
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
			if row.name == "LastStoredSequence" {
				leaveAt = 1
			}
			s.leaveAt(t, row.kind, subject, leaveAt)
			seq, err := row.read(testwait.Context(t), s.client, subject, stored[0], time.Now().Add(-time.Minute))
			if row.name == "LastStoredSequence" {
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

// Where the leader's end of the subject cannot be read either, a read that missed answers that
// error, and reads no more.
func TestAStoredReadThatCannotReadTheEndAnswersThatError(t *testing.T) {
	t.Parallel()
	for _, row := range storedReads[:2] {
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

// A kept lane's cursor the leader lists and does not return is an error, never the zero cursor of
// a lane no walk has written one for, from which every copy would be walked again.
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

// Dispatch's wait for a direct send's origin record (DirectSendReceivedAt) polls it with single
// reads, whose "absent" decides nothing, and reads the subject's end once, at its first read with
// 250 ms or less of its deadline left, where a record the leader lists but cannot read is
// bus.ErrUnreadableSubject, never an absent record.
func TestADirectSendRecordWaitReadsTheEndOnceNearItsDeadline(t *testing.T) {
	t.Parallel()
	s := newUnreadableStream(t)
	const session, wait = "ses_direct_unreadable", time.Second
	message, requestKey, replyToken := uuid.NewString(), uuid.NewString(), rand.Text()
	subject := bus.DirectSendReceiptPrefix + "origin." + session + "." + message + ".1"
	s.store(t, subject, 1)
	s.reads.Fail(bustest.LastRead, subject, -1)
	ctx, cancel := context.WithTimeout(testwait.Context(t), wait)
	defer cancel()
	started := time.Now()
	_, _, err := s.client.DirectSendReceivedAt(ctx, session, message, 1, requestKey, replyToken)
	took := time.Since(started).Round(time.Millisecond)
	if !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Fatalf("the wait for an origin record the leader lists but cannot read answered %v after %s; want bus.ErrUnreadableSubject from its end read near the %s deadline", err, took, wait)
	}
	var polls, ends, last int
	for i, r := range s.reads.Reads() {
		if r.Kind != bustest.LastRead || r.Subject != subject {
			continue
		}
		if r.NoHeader {
			ends++
		} else {
			polls++
		}
		last = i
		if r.NoHeader && polls < 4 {
			t.Fatalf("read %d of the record, at poll %d, read the subject's end; want only single reads until 250 ms or less of the deadline is left", i, polls)
		}
	}
	if ends != 2 || polls < 4 || !s.reads.Reads()[last].NoHeader {
		t.Fatalf("the wait sent %d single reads and %d end reads of the record in %s, the last an end read %t; want single reads every poll and the end read twice, near the deadline, after which the unreadable record answers at once", polls, ends, took, s.reads.Reads()[last].NoHeader)
	}
}

// A direct send's records that land after the end read of Dispatch's wait, in the last moments
// before its deadline, are seen: after the end read finds the origin record absent, the wait goes
// on polling with single reads to its deadline, and a later read can only turn absent into found.
func TestADirectSendRecordThatLandsAfterTheWaitsEndReadIsSeen(t *testing.T) {
	t.Parallel()
	s := newUnreadableStream(t)
	ctx := testwait.Context(t)
	streamID, err := s.client.StreamID(ctx)
	if err != nil {
		t.Fatalf("read the stream's identity: %v", err)
	}
	const session, wait, landsBefore = "ses_direct_late", time.Second, 70 * time.Millisecond
	message, requestKey, replyToken := uuid.NewString(), uuid.NewString(), rand.Text()
	attempt := bus.DirectSendAttempt{Session: session, Message: message, Attempt: 1}
	pub := bus.DirectSendPublication{StreamID: streamID, Sequence: 1, EventID: "event_direct_late", Epoch: bus.FirstHandlingEpochPrefix + uuid.NewString() + "." + uuid.NewString()}
	handledAt := time.Now().UTC()
	waitCtx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	deadline, _ := waitCtx.Deadline()
	landed := make(chan error, 1)
	go func() {
		time.Sleep(time.Until(deadline.Add(-landsBefore)))
		if err := s.client.RecordDirectSendOrigin(ctx, attempt, pub); err != nil {
			landed <- err
			return
		}
		landed <- s.client.RecordDirectSendHandling(ctx, attempt, pub, requestKey, replyToken, handledAt)
	}()
	at, eventID, err := s.client.DirectSendReceivedAt(waitCtx, session, message, 1, requestKey, replyToken)
	if writeErr := testwait.Receive(t, "the records' writes", landed); writeErr != nil {
		t.Fatalf("write the records %s before the wait's deadline: %v", landsBefore, writeErr)
	}
	if err != nil || !at.Equal(handledAt) || eventID != pub.EventID {
		t.Fatalf("the wait whose records landed %s before its deadline answered %v, %q, %v; want %v and %q", landsBefore, at, eventID, err, handledAt, pub.EventID)
	}
}

const unansweredReadDeadline = 20 * time.Second

// A read whose request the leader does not answer asks again within the caller's deadline, so a
// server that has lost its leader holds the read for one try, not for the whole deadline.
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
