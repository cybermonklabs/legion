//go:build natslive

package bus

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testwait"
)

// sendRecords keeps each ConditionalSend a client's seam hands it, in the order sent.
type sendRecords struct {
	mu   sync.Mutex
	sent []ConditionalSend
}

func (r *sendRecords) record(send ConditionalSend) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sent = append(r.sent, send)
}

// take is each record handed since the last take.
func (r *sendRecords) take() []ConditionalSend {
	r.mu.Lock()
	defer r.mu.Unlock()
	sent := r.sent
	r.sent = nil
	return sent
}

// readWindow is when a read of the test's began and ended, by the test's clock.
type readWindow struct{ begun, ended time.Time }

// timed runs read and answers when it began and ended.
func timed(t *testing.T, what string, read func() error) readWindow {
	t.Helper()
	begun := time.Now()
	if err := read(); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	return readWindow{begun: begun, ended: time.Now()}
}

// requireOneSend fails the test unless sent holds one record, of a write to stream's subject
// conditional on expects at expected, and answers it.
func requireOneSend(t *testing.T, what string, sent []ConditionalSend, stream, subject, expects string, expected uint64) ConditionalSend {
	t.Helper()
	if len(sent) != 1 {
		t.Fatalf("%s: the seam recorded %d sends %+v, want 1", what, len(sent), sent)
	}
	requireSend(t, what, sent[0], stream, subject, expects, expected)
	return sent[0]
}

// requireSend fails the test unless send is a write to stream's subject conditional on expects at
// expected, on a numbered connection.
func requireSend(t *testing.T, what string, send ConditionalSend, stream, subject, expects string, expected uint64) {
	t.Helper()
	if send.Stream != stream || send.Subject != subject || send.Expects != expects || send.Expected != expected || send.Conn == 0 || send.Sent.IsZero() {
		t.Fatalf("%s: the seam recorded %+v, want a send to %s of stream %s conditional on %s at %d, on a numbered connection, at a time", what, send, subject, stream, expects, expected)
	}
}

// requireRestsOn fails the test unless send names the read of stream's subject that answered
// answered and was made within window, before send.
func requireRestsOn(t *testing.T, what string, send ConditionalSend, stream, subject string, answered uint64, window readWindow) {
	t.Helper()
	read := send.Rests
	if read == nil {
		t.Fatalf("%s: the seam names no read, want the read of %s that answered %d", what, subject, answered)
	}
	if read.Stream != stream || read.Subject != subject || read.Answered != answered {
		t.Fatalf("%s: the seam names the read %+v, want the read of %s of stream %s that answered %d", what, *read, subject, stream, answered)
	}
	if read.At.Before(window.begun) || read.At.After(window.ended) || read.At.After(send.Sent) {
		t.Fatalf("%s: the seam names a read made at %s, want the one made between %s and %s, before the send at %s", what, read.At, window.begun, window.ended, send.Sent)
	}
	if read.Conn == 0 {
		t.Fatalf("%s: the seam names a read on connection 0, want a numbered connection", what)
	}
}

// The bus's test seam (RecordConditionalSendsForTest) hands its record each conditional write the
// client sends, with the latest earlier read of the subject the write's condition names that
// answered the sequence the write expects, and each one's connection and time: a key read at 3 and
// later at 5 gives a write conditional on 3 the first read and one on 5 the second, whichever read
// it was (a stream message get, a leader read of a key); a guarded create at 0 names the guard's
// read that found no message; a put fenced on a head subject names the read of that subject; a
// write after no read of its subject names none, and a put with no condition is not recorded;
// each message of an atomic batch names its own read; a write on the connection after a read's
// names the read's connection and its own. With the seam unset nothing is recorded, and no read
// made then is kept. The negative controls are a seam that names the latest read of the subject
// whatever sequence it answered, which names the second read for the write conditional on 3, and
// one that looks up the written subject in place of the subject the condition names, which names
// no read for the head-fenced put.
func TestTheConditionalSendSeamNamesTheReadItsConditionRestsOn(t *testing.T) {
	t.Parallel()
	const bucket = "seam"
	stream := "KV_" + bucket
	key := func(name string) string { return "$KV." + bucket + "." + name }
	client, js := keyBucket(t, bucket)
	ctx := testwait.Context(t)
	records := &sendRecords{}
	restore := client.RecordConditionalSendsForTest(records.record)

	storeMessage(t, js, key("a"), nil, "a")
	storeMessage(t, js, key("b"), nil, "b")
	if at := storeMessage(t, js, key("k"), nil, "k at 3"); at != 3 {
		t.Fatalf("k stored at %d, want 3", at)
	}
	atThree := timed(t, "the first read of k", func() error {
		first, err := client.LastBySubject(ctx, stream, key("k"))
		if err == nil && first.Sequence != 3 {
			err = errors.New("it found k at another sequence than 3")
		}
		return err
	})
	storeMessage(t, js, key("b"), nil, "b again")
	if at := storeMessage(t, js, key("k"), nil, "k at 5"); at != 5 {
		t.Fatalf("k stored at %d, want 5", at)
	}
	kv, err := OpenKeyValue(ctx, client.Connection(), client.JS(), bucket)
	if err != nil {
		t.Fatalf("open bucket %s on the client's connection: %v", bucket, err)
	}
	atFive := timed(t, "the second read of k", func() error {
		second, err := kv.ReadFromLeader(ctx, "k")
		if err == nil && second.Revision != 5 {
			err = errors.New("it found k at another revision than 5")
		}
		return err
	})
	if _, err := client.UpdateKey(ctx, bucket, "k", []byte("at 3"), 3); !errors.Is(err, ErrWrongLastSequence) {
		t.Fatalf("the update of k conditional on 3 = %v, want ErrWrongLastSequence", err)
	}
	updated, err := client.UpdateKey(ctx, bucket, "k", []byte("at 5"), 5)
	if err != nil {
		t.Fatalf("the update of k conditional on 5: %v", err)
	}
	sent := records.take()
	if len(sent) != 2 {
		t.Fatalf("the two updates of k left %d records %+v, want 2", len(sent), sent)
	}
	requireSend(t, "the update of k conditional on 3", sent[0], stream, key("k"), key("k"), 3)
	requireRestsOn(t, "the update of k conditional on 3", sent[0], stream, key("k"), 3, atThree)
	requireSend(t, "the update of k conditional on 5", sent[1], stream, key("k"), key("k"), 5)
	requireRestsOn(t, "the update of k conditional on 5", sent[1], stream, key("k"), 5, atFive)
	first := sent[0].Conn

	guarded := time.Now()
	if _, err := CreateIfAbsent(ctx, JetStreamAPI{Requests: client.APIRequester()}, stream, key("c"), guardWriter, func(ctx context.Context, expected uint64) (uint64, error) {
		return client.UpdateKey(ctx, bucket, "c", []byte("created"), expected)
	}); err != nil {
		t.Fatalf("the guarded create of c: %v", err)
	}
	create := requireOneSend(t, "the guarded create of c", records.take(), stream, key("c"), key("c"), 0)
	requireRestsOn(t, "the guarded create of c", create, stream, key("c"), 0, readWindow{begun: guarded, ended: create.Sent})

	head := storeMessage(t, js, key("h"), nil, "head")
	headRead := timed(t, "the read of the head subject", func() error {
		read, err := client.NextBySubject(ctx, stream, key("h"), 1)
		if err == nil && read.Sequence != head {
			err = errors.New("it found another message than the head")
		}
		return err
	})
	if _, err := client.PutKeyIfSubjectAt(ctx, bucket, "t", []byte("text"), key("h"), head); err != nil {
		t.Fatalf("the put of t fenced on the head subject: %v", err)
	}
	fenced := requireOneSend(t, "the put of t fenced on the head subject", records.take(), stream, key("t"), key("h"), head)
	requireRestsOn(t, "the put of t fenced on the head subject", fenced, stream, key("h"), head, headRead)

	if _, err := client.PublishIfLastSubjectSequence(ctx, stream, SubjectWrite{Subject: key("z"), Data: []byte("unread")}, "", 0); err != nil {
		t.Fatalf("the write of z, which the client never read: %v", err)
	}
	if unread := requireOneSend(t, "the write of z", records.take(), stream, key("z"), key("z"), 0); unread.Rests != nil {
		t.Fatalf("the write of z, which the client never read, names the read %+v, want none", *unread.Rests)
	}
	if _, err := client.PutKey(ctx, bucket, "z", []byte("whatever it holds")); err != nil {
		t.Fatalf("the put of z whatever it holds: %v", err)
	}
	if sent := records.take(); len(sent) != 0 {
		t.Fatalf("the put of z whatever it holds, which carries no condition, was recorded as %+v, want nothing", sent)
	}

	const batchStream = "SEAM_BATCH"
	if _, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: batchStream, Subjects: []string{"seam.batch.>"}, Storage: jetstream.MemoryStorage, AllowAtomicPublish: true}); err != nil {
		t.Fatalf("create stream %s: %v", batchStream, err)
	}
	batchReads := map[string]readWindow{}
	for _, subject := range []string{"seam.batch.a", "seam.batch.b"} {
		batchReads[subject] = timed(t, "the read of "+subject, func() error {
			_, err := client.LastBySubject(ctx, batchStream, subject)
			if errors.Is(err, ErrNoMessage) {
				return nil
			}
			return errors.Join(errors.New("it found a message"), err)
		})
	}
	if _, err := client.PublishBatch(ctx, batchStream, []BatchMessage{{Subject: "seam.batch.a", Data: []byte("a")}, {Subject: "seam.batch.b", Data: []byte("b")}}); err != nil {
		t.Fatalf("the batch: %v", err)
	}
	batch := records.take()
	if len(batch) != 2 {
		t.Fatalf("the batch of two messages left %d records %+v, want 2", len(batch), batch)
	}
	for i, subject := range []string{"seam.batch.a", "seam.batch.b"} {
		requireSend(t, "the batch's message on "+subject, batch[i], batchStream, subject, subject, 0)
		requireRestsOn(t, "the batch's message on "+subject, batch[i], batchStream, subject, 0, batchReads[subject])
	}

	for _, send := range []ConditionalSend{sent[1], create, fenced, batch[0], batch[1]} {
		if send.Conn != first || send.Rests.Conn != first {
			t.Fatalf("on one connection, the seam recorded %+v, want it and its read on connection %d", send, first)
		}
	}
	before := client.ConnectedConn()
	onFirst := timed(t, "the read of k before the connection is replaced", func() error {
		read, err := client.LastBySubject(ctx, stream, key("k"))
		if err == nil && read.Sequence != updated {
			err = errors.New("it found k at another sequence than its update's")
		}
		return err
	})
	client.Sever()
	testwait.Until(t, "the client's next connection", func() (*nats.Conn, bool) {
		conn := client.ConnectedConn()
		return conn, conn != nil && conn != before
	})
	if _, err := client.UpdateKey(ctx, bucket, "k", []byte("on the next connection"), updated); err != nil {
		t.Fatalf("the update of k on the next connection: %v", err)
	}
	next := requireOneSend(t, "the update of k on the next connection", records.take(), stream, key("k"), key("k"), updated)
	requireRestsOn(t, "the update of k on the next connection", next, stream, key("k"), updated, onFirst)
	if next.Rests.Conn != first || next.Conn == first {
		t.Fatalf("a read on connection %d and a write on the next were recorded on connections %d and %d, want %d and another", first, next.Rests.Conn, next.Conn, first)
	}

	restore()
	unsetRead, err := client.LastBySubject(ctx, stream, key("k"))
	if err != nil {
		t.Fatalf("the read of k with the seam unset: %v", err)
	}
	again, err := client.UpdateKey(ctx, bucket, "k", []byte("unset"), unsetRead.Sequence)
	if err != nil {
		t.Fatalf("the update of k with the seam unset: %v", err)
	}
	if sent := records.take(); len(sent) != 0 {
		t.Fatalf("with the seam unset, it recorded %+v, want nothing", sent)
	}
	if read, err := client.LastBySubject(ctx, stream, key("k")); err != nil || read.Sequence != again {
		t.Fatalf("the read of k with the seam unset found %+v, %v; want k at %d", read, err, again)
	}
	defer client.RecordConditionalSendsForTest(records.record)()
	if _, err := client.UpdateKey(ctx, bucket, "k", []byte("set again"), again); err != nil {
		t.Fatalf("the update of k once the seam is set again: %v", err)
	}
	if kept := requireOneSend(t, "the update of k once the seam is set again", records.take(), stream, key("k"), key("k"), again); kept.Rests != nil {
		t.Fatalf("the seam set again names %+v, a read made while it was unset, want none", *kept.Rests)
	}
}
