// The atomic batch write of a stream: PublishBatch stores its messages together or not at all, each
// under its own expectation, through nats-server's atomic publish (Nats-Batch-Id,
// Nats-Batch-Sequence, Nats-Batch-Commit), which the stream must allow (allow_atomic).

package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nuid"
)

// BatchMessage is one message of an atomic batch (PublishBatch): Data on Subject, stored only while
// the last sequence of ExpectedSubject, or of Subject where ExpectedSubject is empty, is
// ExpectedSubjectSeq, 0 while that subject holds no message.
type BatchMessage struct {
	Subject            string
	Data               []byte
	ExpectedSubjectSeq uint64
	ExpectedSubject    string
}

// ErrBatchConflict is wrapped by the error of a batch one of whose expectations the stream refused:
// the subject it names moved past it. Nothing was stored, and the caller decides again from fresh
// reads.
var ErrBatchConflict = errors.New("bus: an expectation of the batch refused it")

// ErrBatchBusy is wrapped by the error of a batch the stream refused while another write of a
// subject it expects is in flight, or while the stream holds its limit of open atomic batches.
// Nothing was stored, and the caller reads again and sends again within its time.
var ErrBatchBusy = errors.New("bus: the stream refused the batch while other writes are in flight")

// ErrBatchUnsent is wrapped by the error of a batch whose sending ended or whose final store
// permission refused a message before its commit went out (PublishBatchSentWithin): the stream
// stores none of it.
var ErrBatchUnsent = errors.New("bus: the batch was refused before its commit was sent")

// maxOpenBatches is how many atomic batches one client holds open at once; a third waits. A replica
// writes through one client, or through clients that share their open batches (ShareOpenBatches), so
// twenty replicas hold at most 40 open on a stream, below the 50 that nats-server v2.15.4 allows each
// stream (streamDefaultMaxAtomicBatchInflightPerStream).
const maxOpenBatches = 2

const openBatchTimeout = 10 * time.Second

// jsAtomicPublishTooManyInflight is nats-server's code for an atomic batch the stream refused at its
// limit of open batches (JSAtomicPublishTooManyInflight). nats.go names none.
const jsAtomicPublishTooManyInflight = 10210

// batchAnswer is a stream's answer to an atomic batch's commit: the sequence it stored the last
// message at and the batch's message count, or its refusal.
type batchAnswer struct {
	Stream   string              `json:"stream"`
	Sequence uint64              `json:"seq"`
	Batch    string              `json:"batch"`
	Count    uint64              `json:"count"`
	Error    *jetstream.APIError `json:"error"`
}

// PublishBatch stores msgs in stream as one atomic batch, on the client's connection, and answers
// the sequence each was stored at, in order. Each message carries Nats-Expected-Stream naming
// stream and its own expectation (BatchMessage), and none carries a Nats-Msg-Id. The messages go
// out one at a time under one new Nats-Batch-Id, each after the stream took the one before, and the
// last carries Nats-Batch-Commit; the stream stores every message or none.
//
// It sends each message once and never sends the batch again by itself. A refused expectation is
// ErrBatchConflict; a write in flight on an expected subject, or the stream's limit of open batches,
// is ErrBatchBusy; the stream of a bucket at its byte limit is ErrBucketFull beside
// ErrStreamRefused (refusedWrite), and any other refusal is refusedWrite's: nothing was stored. A
// commit that drew no answer under a live ctx is ErrUnacknowledged, and the caller reads back what
// it wrote. A batch that ends before its commit, ctx's end among them, leaves an open batch that the
// stream drops once its batch timeout passes after the last message it took, 10 seconds in
// nats-server v2.15.4, with nothing stored. The client holds at most maxOpenBatches batches open at
// once, and a further one waits for one of them to end, or for ctx's end. A batch ends for the
// client where none of its messages went out, or once the stream answered its commit or refused one
// of its messages; any other batch the stream may still hold open. One whose sending ended after an
// answered message keeps its place until openBatchTimeout has passed after it returns. One whose
// last message's answer did not come before it returned waits openBatchTimeout more for that answer:
// a late answer that refuses the message or answers the commit gives the place back at once, one
// that shows the stream took the message keeps it until openBatchTimeout has passed after that
// answer, and with none the place is given back openBatchTimeout after the return. A batch a message
// of which the client's WithSendCheck refuses is that check's error, and no message of it is sent.
func (c *Client) PublishBatch(ctx context.Context, stream string, msgs []BatchMessage) ([]uint64, error) {
	return c.PublishBatchSentWithin(ctx, ctx, stream, msgs)
}

// PublishBatchSentWithin is PublishBatch whose messages go out only while sending lives: each
// message is handed to the connection only where sending has not ended by then, on the goroutine
// that sends it, and once it ends no further message goes out and it answers ErrBatchUnsent, since
// a batch whose commit was not sent stores nothing, while ctx alone bounds the wait for each answer,
// the commit's among them. So a write whose answer may outlive the request that made it sends
// nothing after that request's end and still learns the fate of a commit it sent.
func (c *Client) PublishBatchSentWithin(ctx, sending context.Context, stream string, msgs []BatchMessage) ([]uint64, error) {
	id := nuid.Next()
	named := func(err error) error {
		return fmt.Errorf("bus: store a batch of %d messages in stream %s under the batch id %s: %w", len(msgs), stream, id, err)
	}
	if len(msgs) == 0 {
		return nil, named(errors.New("the batch holds no message"))
	}
	if err := checkName("stream", stream); err != nil {
		return nil, named(err)
	}
	batch := make([]*nats.Msg, len(msgs))
	for i, msg := range msgs {
		if err := checkSubject(msg.Subject); err != nil {
			return nil, named(err)
		}
		header := nats.Header{}
		header.Set(jetstream.ExpectedStreamHeader, stream)
		header.Set(jetstream.ExpectedLastSubjSeqHeader, strconv.FormatUint(msg.ExpectedSubjectSeq, 10))
		if msg.ExpectedSubject != "" {
			if err := CheckFilterSubject(msg.ExpectedSubject); err != nil {
				return nil, named(err)
			}
			header.Set(jetstream.ExpectedLastSubjSeqSubjHeader, msg.ExpectedSubject)
		}
		header.Set("Nats-Batch-Id", id)
		header.Set("Nats-Batch-Sequence", strconv.Itoa(i+1))
		if i == len(msgs)-1 {
			header.Set("Nats-Batch-Commit", "1")
		}
		batch[i] = &nats.Msg{Subject: msg.Subject, Header: header, Data: msg.Data}
		if err := c.sendCheck.allows(stream, batch[i]); err != nil {
			return nil, named(err)
		}
	}
	release, err := c.openBatch(ctx)
	if err != nil {
		return nil, named(err)
	}
	var opened, ended bool
	var unanswered <-chan time.Time
	defer func() {
		switch {
		case !opened || ended:
			release()
		case unanswered != nil:
			go holdOpenBatch(time.Now(), unanswered, release)
		default:
			time.AfterFunc(openBatchTimeout, release)
		}
	}()
	conn, err := c.liveConnection()
	if err != nil {
		return nil, named(err)
	}
	ctx, cancel := c.requestBound(ctx)
	defer cancel()
	send := func(msg *nats.Msg) (*nats.Msg, bool, error) {
		if err := c.storeGate.open(ctx); err != nil {
			return nil, false, err
		}
		if err := c.connectionReady(ctx, conn); err != nil {
			return nil, false, err
		}
		if err := sending.Err(); err != nil {
			return nil, false, fmt.Errorf("%w: %w", ErrBatchUnsent, err)
		}
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		if recorder := c.conditionalSends.Load(); recorder != nil {
			recorder.sent(stream, msg, c.ownClock().Now(), conn)
		}
		late := make(chan time.Time, 1)
		answerCtx, cancelAnswer := context.WithCancel(context.WithoutCancel(ctx))
		stopAnswer := context.AfterFunc(ctx, func() { time.AfterFunc(openBatchTimeout, cancelAnswer) })
		run := startBounded(func() (*nats.Msg, error) {
			defer cancelAnswer()
			defer stopAnswer()
			defer close(late)
			if err := sending.Err(); err != nil {
				return nil, fmt.Errorf("%w: %w", ErrBatchUnsent, err)
			}
			if err := c.storeGate.allows(); err != nil {
				return nil, fmt.Errorf("%w: %w", ErrBatchUnsent, err)
			}
			reply, err := conn.RequestMsgWithContext(answerCtx, msg)
			if err == nil {
				at := time.Now()
				if len(reply.Data) != 0 {
					at = time.Time{}
				}
				late <- at
			}
			return reply, err
		})
		log := func() *slog.Logger { return loggerOwning(conn) }
		var reply *nats.Msg
		var err error
		select {
		case got := <-run.answers:
			got.raise(log)
			reply, err = got.value, got.err
		case <-ctx.Done():
			if got, ok := run.ready(); ok {
				got.raise(log)
				reply, err = got.value, got.err
			} else {
				err = run.leave(log, ctx.Err())
				unanswered = late
			}
		}
		if errors.Is(err, ErrBatchUnsent) {
			return nil, false, err
		}
		if errors.Is(err, nats.ErrNoResponders) {
			return nil, false, fmt.Errorf("%w: %w", ErrNoStreamResponder, err)
		}
		opened = true
		return reply, true, err
	}
	commit := batch[len(batch)-1]
	for i, msg := range batch[:len(batch)-1] {
		reply, _, err := send(msg)
		if err != nil {
			return nil, named(c.refused(err, msg))
		}
		if len(reply.Data) != 0 {
			ended = true
			var answer batchAnswer
			if err := json.Unmarshal(reply.Data, &answer); err != nil || answer.Error == nil {
				return nil, named(fmt.Errorf("the stream answered message %d with %q, want an empty answer", i+1, reply.Data))
			}
			return nil, named(batchRefusal(stream, answer.Error))
		}
		if c.batchStaged != nil {
			c.batchStaged(id, i+1)
		}
	}
	reply, sent, err := send(commit)
	if err != nil {
		return nil, named(unacknowledged(c.refused(err, commit), sent && sendUnanswered(err)))
	}
	ended = true
	var answer batchAnswer
	if err := json.Unmarshal(reply.Data, &answer); err != nil {
		return nil, named(unacknowledged(fmt.Errorf("decode the stream's answer %q: %w", reply.Data, err), true))
	}
	if answer.Error != nil {
		return nil, named(batchRefusal(stream, answer.Error))
	}
	count := uint64(len(batch))
	if answer.Batch != id || answer.Count != count || answer.Sequence < count {
		return nil, named(unacknowledged(fmt.Errorf("the stream's answer %q names no commit of this batch", reply.Data), true))
	}
	seqs := make([]uint64, count)
	for n := range seqs {
		seqs[n] = answer.Sequence - count + 1 + uint64(n)
	}
	return seqs, nil
}

func holdOpenBatch(returned time.Time, late <-chan time.Time, release func()) {
	from := returned
	if at, answered := <-late; answered {
		if at.IsZero() {
			release()
			return
		}
		if at.After(from) {
			from = at
		}
	}
	time.AfterFunc(time.Until(from.Add(openBatchTimeout)), release)
}

// openBatch takes one of the client's maxOpenBatches open batches, waiting for one to end while all
// are taken, and answers the function that gives it back.
func (c *Client) openBatch(ctx context.Context) (func(), error) {
	c.openBatchesOnce.Do(func() { c.openBatches = make(chan struct{}, maxOpenBatches) })
	select {
	case c.openBatches <- struct{}{}:
		return func() { <-c.openBatches }, nil
	default:
	}
	if c.batchQueued != nil {
		c.batchQueued()
	}
	select {
	case c.openBatches <- struct{}{}:
		return func() { <-c.openBatches }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// ShareOpenBatches has c's atomic batches count against the open batches of with, which c takes in
// place of its own before its first batch. Clients that share one client's open batches, as each
// pinned connection of a replica shares its storage connection's, hold at most maxOpenBatches open
// among them, so a client that replaces another keeps the places of batches the stream may still
// hold open from the one before.
func (c *Client) ShareOpenBatches(with *Client) {
	with.openBatchesOnce.Do(func() { with.openBatches = make(chan struct{}, maxOpenBatches) })
	c.openBatchesOnce.Do(func() { c.openBatches = with.openBatches })
}

// batchRefusal is answer, the stream's refusal of an atomic batch to stream, named as the bus value
// it is: ErrBatchConflict for a refused expectation, ErrBatchBusy for a write in flight on an
// expected subject (10164) or the stream's limit of open batches, and refusedWrite's value
// otherwise.
func batchRefusal(stream string, answer *jetstream.APIError) error {
	switch answer.ErrorCode {
	case jetstream.JSErrCodeStreamWrongLastSequence:
		return fmt.Errorf("%w: %w", ErrBatchConflict, answer)
	case jetstream.JSErrCodeStreamWrongLastSequenceConstant, jsAtomicPublishTooManyInflight:
		return fmt.Errorf("%w: %w", ErrBatchBusy, answer)
	}
	return refusedWrite(stream, answer)
}
