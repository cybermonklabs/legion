// An ordered read of a stream a service names, under a filter, from a sequence on: OpenReader makes
// a consumer of the stream that takes no acknowledgement, Next answers the messages it holds in
// order and the count still to come, and Close deletes it. The catch-up service reads a session's
// mailbox this way for each run, its readers named apart from every other consumer of the stream.

package bus

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nuid"
)

// ReaderOption configures a reader (OpenReader).
type ReaderOption interface{ applyReader(*readerOpts) }

type readerOption func(*readerOpts)

func (o readerOption) applyReader(opts *readerOpts) { o(opts) }

type readerOpts struct {
	idle         time.Duration
	prefix       string
	noEmptyCount bool
}

// defaultReaderIdle is how long the server keeps a reader that no pull reaches, for a reader opened
// without WithReaderIdle.
const defaultReaderIdle = 5 * time.Minute

// defaultReaderPrefix begins the consumer name of a reader opened without WithReaderName.
const defaultReaderPrefix = "envoy-reader-"

// WithReaderIdle is how long the server keeps the reader's consumer after the last pull reaches it
// (its inactivity limit), in place of defaultReaderIdle, so a reader its process left behind is
// removed by the server. A caller whose reads may pause for longer than the default takes its own.
func WithReaderIdle(idle time.Duration) ReaderOption {
	return readerOption(func(o *readerOpts) { o.idle = idle })
}

// WithReaderName begins the name of the reader's consumer with prefix, in place of
// defaultReaderPrefix; the bus adds a unique suffix. It is how an operator tells one service's
// readers apart from every other consumer of the stream.
func WithReaderName(prefix string) ReaderOption {
	return readerOption(func(o *readerOpts) { o.prefix = prefix })
}

// WithoutEmptyPullCount has a pull that takes no message answer a pending count of 0, with no read
// of the consumer's count (CONSUMER.INFO), for a caller that ends its read by what it takes and
// reads no count from an empty pull: its grant then needs no read of its readers' state.
func WithoutEmptyPullCount() ReaderOption {
	return readerOption(func(o *readerOpts) { o.noEmptyCount = true })
}

// ErrPullUnanswered ends a reader read under AskAgain: a pull of its consumer drew no answer, or only
// part of one, so the consumer may have sent messages that never arrived. The messages Next answered
// stand, and a reader opened after the last of them goes on with none skipped or repeated.
var ErrPullUnanswered = errors.New("bus: no server answered a pull of the reader's consumer whole")

// pullExpiry is when nats.go ends a no_wait pull that the server has not ended, with the messages
// that came and no error (jetstream's fetch, whose expiry timer runs a second past the pull's).
const pullExpiry = time.Second

// Reader is an ordered read OpenReader opened, until Close.
type Reader struct {
	client         *Client
	stream, filter string
	opts           readerOpts
	js             jetstream.JetStream
	// consumer is the reader's consumer now, name its name, delivered the delivery sequence of the
	// last message Next answered from it (0 before the first), and next the stream sequence the
	// reader reads from: one past the last message Next answered, or the start before the first.
	consumer  jetstream.Consumer
	name      string
	delivered uint64
	next      uint64
	// left are the names of the consumers the reader asked the server to make or to delete and drew
	// no answer about, which Close deletes beside its own.
	left []string
	// failed is the failure of the Next that ended the reader, nil while the reader reads.
	failed error
}

// OpenReader opens an ordered read of stream from sequence start on (0 or 1 for the stream's first
// message), under filter (wildcards allowed): a consumer of the stream with no acknowledgement,
// memory storage, one replica and an inactivity limit (WithReaderIdle), named with a prefix
// (WithReaderName) and a unique suffix. It sends nothing but the consumer's create, which ctx
// bounds; one carrying no deadline is bounded by the client's request wait (jetStreamWait). A
// stream that does not exist is ErrNoStream. A filter a read cannot filter on is
// ErrInvalidSubject, refused before anything is sent.
//
// Under AskAgain a create that no leader answers is asked again under a new name, since the server
// can have placed the first consumer on a member that is gone, where its name stays taken. A create
// that ctx ends then answers a reader beside the error, which only Close takes: it deletes each
// consumer the reader asked for.
//
// On a client made with WithoutReconnect, a call of the reader's made once the client's connection
// is down sends nothing and answers ErrConnectionEnded, as every call of such a client does.
func (c *Client) OpenReader(ctx context.Context, stream, filter string, start uint64, options ...ReaderOption) (*Reader, error) {
	opts := readerOpts{idle: defaultReaderIdle, prefix: defaultReaderPrefix}
	for _, option := range options {
		option.applyReader(&opts)
	}
	named := func(err error) error {
		return fmt.Errorf("bus: open a reader of stream %s under %s from %d: %w", stream, filter, start, err)
	}
	if err := checkName("stream", stream); err != nil {
		return nil, named(err)
	}
	if err := CheckFilterSubject(filter); err != nil {
		return nil, named(err)
	}
	conn, err := c.liveConnection()
	if err != nil {
		return nil, named(err)
	}
	js, err := jetstream.New(conn, jetstream.WithDefaultTimeout(c.jetStreamWait()))
	if err != nil {
		return nil, named(err)
	}
	r := &Reader{client: c, stream: stream, filter: filter, opts: opts, js: js, next: start}
	if err := r.open(ctx); err != nil {
		if len(r.left) == 0 {
			return nil, named(err)
		}
		r.failed = err
		return r, named(err)
	}
	return r, nil
}

// open makes the reader's consumer from r.next on.
func (r *Reader) open(ctx context.Context) error {
	config := jetstream.ConsumerConfig{
		DeliverPolicy:     jetstream.DeliverAllPolicy,
		AckPolicy:         jetstream.AckNonePolicy,
		FilterSubject:     r.filter,
		MemoryStorage:     true,
		Replicas:          1,
		InactiveThreshold: r.opts.idle,
	}
	if r.next > 1 {
		config.DeliverPolicy = jetstream.DeliverByStartSequencePolicy
		config.OptStartSeq = r.next
	}
	_, again := asksAgain(ctx)
	consumer, err := askLeader(ctx, func(ctx context.Context) (jetstream.Consumer, error) {
		config.Name = r.opts.prefix + nuid.Next()
		if err := r.client.connectionReady(ctx, r.js.Conn()); err != nil {
			return nil, err
		}
		consumer, err := r.js.CreateConsumer(ctx, r.stream, config)
		if err != nil {
			if again && ctx.Err() != nil {
				r.left = append(r.left, config.Name)
			}
			return nil, jetStreamAnswer(err)
		}
		return consumer, nil
	})
	if err != nil {
		return err
	}
	r.consumer, r.name, r.delivered = consumer, config.Name, 0
	return nil
}

// Next answers up to max messages the reader holds, in stream order from where the last call ended,
// and the count of messages under the filter still to come after them, and waits for none: one
// pull that asks the consumer for what it holds now (no_wait). A pull that takes none answers the
// consumer's pending count, read from the server (CONSUMER.INFO), or 0 with no read on a reader
// opened WithoutEmptyPullCount. The count is the server's when it is asked: a message stored a
// moment before may not be counted yet.
//
// Next never skips a stream message: a gap in its consumer's delivery sequence is a delivery the
// reader lost, so it deletes the consumer and makes a new one from just after the last message it
// answered, and goes on there. The messages it answers are those before the gap, with the new
// consumer's pending count; where the gap came first, it pulls once from the new consumer.
//
// A no-responder before any delivery, or on the empty pull's pending-count read, is retried on the
// same consumer after pullRetryWait: its request route may not be available yet. No other failure,
// or failed pull that already took a delivery, is retried. ctx bounds the whole call; one carrying
// no deadline is bounded by the client's request wait (jetStreamWait). On a client made with
// WithoutReconnect, a pull or a pending-count read that the connection's close ends answers
// ErrConnectionEnded too.
//
// A Next that fails, but for its refusal of a max of 0 or less, ends the reader: its pull may have
// taken messages from the consumer that it does not answer, which the reader's cursor has passed,
// so every later Next reads nothing and answers that failure again. The caller closes the reader
// and opens another from the sequence after the last message it was answered. Under AskAgain a pull
// that no server answers, whether it finds no responder for AskAgain's wait or nats.go ends it at
// pullExpiry, ends the reader so with ErrPullUnanswered, once the messages that came are answered.
func (r *Reader) Next(ctx context.Context, max int) ([]SubjectMessage, uint64, error) {
	if answer := r.client.readerReads.Load(); answer != nil {
		return (*answer)(ReaderRead{Stream: r.stream, Filter: r.filter, Start: r.next, Max: max}, func() ([]SubjectMessage, uint64, error) {
			return r.nextBatch(ctx, max)
		})
	}
	return r.nextBatch(ctx, max)
}

func (r *Reader) nextBatch(ctx context.Context, max int) ([]SubjectMessage, uint64, error) {
	from := r.next
	named := func(err error) error {
		return fmt.Errorf("bus: read stream %s under %s from %d: %w", r.stream, r.filter, from, err)
	}
	if max <= 0 {
		return nil, 0, named(fmt.Errorf("a read of %d messages", max))
	}
	if r.failed != nil {
		return nil, 0, named(fmt.Errorf("an earlier read failed and ended the reader: %w", r.failed))
	}
	ctx, cancel := r.client.requestBound(ctx)
	defer cancel()
	messages, pending, err := r.read(ctx, max)
	if errors.Is(err, ErrPullUnanswered) && len(messages) > 0 {
		r.failed = err
		return messages, pending, nil
	}
	if err != nil {
		r.failed = err
		return nil, 0, named(err)
	}
	return messages, pending, nil
}

// read is nextBatch's pulls within ctx, its restart after a lost delivery and its read of the
// pending count after an empty pull. With ErrPullUnanswered it answers the messages that came.
func (r *Reader) read(ctx context.Context, max int) ([]SubjectMessage, uint64, error) {
	for restarted := false; ; restarted = true {
		messages, pending, lost, err := r.pull(ctx, max)
		if err != nil {
			return messages, pending, err
		}
		if lost {
			if err := r.restart(ctx); err != nil {
				return nil, 0, err
			}
			if len(messages) == 0 && !restarted {
				continue
			}
			return messages, r.consumer.CachedInfo().NumPending, nil
		}
		if len(messages) == 0 && !r.opts.noEmptyCount {
			for {
				if err := r.client.connectionReady(ctx, r.js.Conn()); err != nil {
					return nil, 0, err
				}
				info, err := r.consumer.Info(ctx)
				if err == nil {
					pending = info.NumPending
					break
				}
				if !errors.Is(err, nats.ErrNoResponders) {
					return nil, 0, r.client.readConnectionError(jetStreamAnswer(err))
				}
				if err := r.client.ownClock().Sleep(ctx, pullRetryWait); err != nil {
					return nil, 0, err
				}
			}
		}
		return messages, pending, nil
	}
}

// pull retries only a no-responder that took no delivery. A failed partial batch has already
// advanced the consumer and the reader's cursor, so retrying it would skip the messages it took.
// Under AskAgain it retries for AskAgain's wait alone, and then answers ErrPullUnanswered.
func (r *Reader) pull(ctx context.Context, max int) ([]SubjectMessage, uint64, bool, error) {
	again, bounded := asksAgain(ctx)
	began := r.client.ownClock().Now()
	for {
		if err := ctx.Err(); err != nil {
			return nil, 0, false, err
		}
		messages, pending, lost, err := r.pullOnce(ctx, max)
		if !errors.Is(err, nats.ErrNoResponders) || len(messages) != 0 {
			return messages, pending, lost, err
		}
		if bounded && r.client.ownClock().Now().Sub(began) >= again.wait {
			return nil, 0, false, ErrPullUnanswered
		}
		if err := r.client.ownClock().Sleep(ctx, pullRetryWait); err != nil {
			return nil, 0, false, err
		}
	}
}

// pullOnce is one no_wait pull of up to max messages: the messages it took in order, the pending
// count of the last, and whether a delivery gap showed a lost message. On a batch error it keeps
// the messages already collected, so pull can distinguish an unanswered request from a partial
// delivery and never retry past it.
func (r *Reader) pullOnce(ctx context.Context, max int) ([]SubjectMessage, uint64, bool, error) {
	if err := r.client.connectionReady(ctx, r.js.Conn()); err != nil {
		return nil, 0, false, err
	}
	_, again := asksAgain(ctx)
	began := time.Now()
	batch, err := r.consumer.FetchNoWait(max)
	if err != nil {
		return nil, 0, false, r.client.readConnectionError(err)
	}
	var (
		messages []SubjectMessage
		pending  uint64
	)
	delivered := batch.Messages()
	for {
		var msg jetstream.Msg
		select {
		case <-ctx.Done():
			return nil, 0, false, ctx.Err()
		case next, ok := <-delivered:
			if !ok {
				if err := batch.Error(); err != nil {
					return messages, pending, false, r.client.readConnectionError(err)
				}
				if again && len(messages) < max && time.Since(began) >= pullExpiry {
					return messages, pending, false, ErrPullUnanswered
				}
				return messages, pending, false, nil
			}
			msg = next
		}
		meta, err := msg.Metadata()
		if err != nil {
			return nil, 0, false, err
		}
		if meta.Sequence.Consumer != r.delivered+1 {
			return messages, pending, true, nil
		}
		r.delivered, r.next = meta.Sequence.Consumer, meta.Sequence.Stream+1
		pending = meta.NumPending
		messages = append(messages, SubjectMessage{
			Subject:  msg.Subject(),
			Header:   msg.Headers(),
			Data:     msg.Data(),
			Sequence: meta.Sequence.Stream,
			Time:     meta.Timestamp,
		})
	}
}

// restart deletes the reader's consumer, which lost a delivery, and makes a new one from r.next on.
// Under AskAgain the delete waits for its answer no longer than one try, and one that draws none is
// left to Close.
func (r *Reader) restart(ctx context.Context) error {
	again, ok := asksAgain(ctx)
	if !ok {
		if err := r.deleteConsumer(ctx, r.name); err != nil {
			return err
		}
		return r.open(ctx)
	}
	try, cancel := context.WithTimeout(ctx, again.wait)
	err := r.deleteConsumer(try, r.name)
	silent := noLeaderAnswered(ctx, try, err)
	cancel()
	switch {
	case silent:
		r.left = append(r.left, r.name)
	case err != nil:
		return err
	}
	return r.open(ctx)
}

// Close deletes the reader's consumer, and each one it asked for that no server answered it about
// (AskAgain), through the client's connection now, so a consumer the stream still holds is deleted
// after the client dialled a connection in place of the closed one the reader was opened on. The
// deletes go together, so one that a member that is gone never answers takes no time of another's. A
// consumer the server already removed, at its inactivity limit, counts as deleted. A client made
// with WithoutReconnect has only the connection the reader was opened on, and a Close made once it
// is down answers ErrConnectionEnded. ctx bounds the deletes; one carrying no deadline is bounded by
// the client's request wait (jetStreamWait).
func (r *Reader) Close(ctx context.Context) error {
	names := r.left
	if r.consumer != nil && !slices.Contains(names, r.name) {
		names = append(slices.Clone(names), r.name)
	}
	failures := make([]error, len(names))
	var deletes sync.WaitGroup
	for i, name := range names {
		deletes.Go(func() {
			if err := r.deleteConsumer(ctx, name); err != nil {
				failures[i] = fmt.Errorf("bus: close the reader %s of stream %s: %w", name, r.stream, err)
			}
		})
	}
	deletes.Wait()
	return errors.Join(failures...)
}

// deleteConsumer deletes the reader's consumer named name through the client's connection now
// (Close), and counts one the server no longer holds as deleted.
func (r *Reader) deleteConsumer(ctx context.Context, name string) error {
	conn, err := r.client.liveConnection()
	if err != nil {
		return err
	}
	if err := r.client.connectionReady(ctx, conn); err != nil {
		return err
	}
	js := r.js
	if conn != js.Conn() {
		if js, err = jetstream.New(conn, jetstream.WithDefaultTimeout(r.client.jetStreamWait())); err != nil {
			return err
		}
	}
	err = js.DeleteConsumer(ctx, r.stream, name)
	if err != nil && !errors.Is(err, jetstream.ErrConsumerNotFound) {
		return jetStreamAnswer(err)
	}
	return nil
}
