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
	"strings"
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
	idle     time.Duration
	prefix   string
	subjects []string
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

// WithReaderSubjects adds literal subjects to the reader's filter: the reader then answers the
// messages under filter or any of subjects, each once, in stream order. A subject that filter
// already matches, or that comes twice, adds nothing, so no two of the consumer's filters overlap.
// A wildcard subject is ErrInvalidSubject, refused before anything is sent, since one could widen
// the read past what its caller weighs.
func WithReaderSubjects(subjects ...string) ReaderOption {
	return readerOption(func(o *readerOpts) { o.subjects = append(o.subjects, subjects...) })
}

// Reader is an ordered read OpenReader opened, until Close.
type Reader struct {
	client         *Client
	stream, filter string
	opts           readerOpts
	filters        []string
	js             jetstream.JetStream
	// consumer is the reader's consumer now, name its name, delivered the delivery sequence of the
	// last message Next answered from it (0 before the first), and next the stream sequence the
	// reader reads from: one past the last message Next answered, or the start before the first.
	consumer  jetstream.Consumer
	name      string
	delivered uint64
	next      uint64
}

// OpenReader opens an ordered read of stream from sequence start on (0 or 1 for the stream's first
// message), under filter (wildcards allowed) and the literal subjects WithReaderSubjects adds: a
// consumer of the stream with no acknowledgement, memory storage, one replica and an inactivity
// limit (WithReaderIdle), named with a prefix (WithReaderName) and a unique suffix. It sends nothing
// but the consumer's create, which ctx bounds; one carrying no deadline is bounded by the client's
// request wait (jetStreamWait). A stream that does not exist is ErrNoStream. A filter a read cannot
// filter on is ErrInvalidSubject, refused before anything is sent.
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
	var filters []string
	for _, subject := range opts.subjects {
		if err := CheckFilterSubject(subject); err != nil {
			return nil, named(err)
		}
		if strings.ContainsAny(subject, "*>") {
			return nil, named(fmt.Errorf("%w: additional subject %q is not literal", ErrInvalidSubject, subject))
		}
		if SubjectContains(filter, subject) || slices.Contains(filters, subject) {
			continue
		}
		if filters == nil {
			filters = make([]string, 1, 1+len(opts.subjects))
			filters[0] = filter
		}
		filters = append(filters, subject)
	}
	conn, err := c.liveConnection()
	if err != nil {
		return nil, named(err)
	}
	js, err := jetstream.New(conn, jetstream.WithDefaultTimeout(c.jetStreamWait()))
	if err != nil {
		return nil, named(err)
	}
	r := &Reader{client: c, stream: stream, filter: filter, filters: filters, opts: opts, js: js, next: start}
	if err := r.open(ctx); err != nil {
		return nil, named(err)
	}
	return r, nil
}

// open makes the reader's consumer from r.next on.
func (r *Reader) open(ctx context.Context) error {
	config := jetstream.ConsumerConfig{
		Name:              r.opts.prefix + nuid.Next(),
		DeliverPolicy:     jetstream.DeliverAllPolicy,
		AckPolicy:         jetstream.AckNonePolicy,
		FilterSubject:     r.filter,
		MemoryStorage:     true,
		Replicas:          1,
		InactiveThreshold: r.opts.idle,
	}
	if len(r.filters) > 0 {
		config.FilterSubject = ""
		config.FilterSubjects = r.filters
	}
	if r.next > 1 {
		config.DeliverPolicy = jetstream.DeliverByStartSequencePolicy
		config.OptStartSeq = r.next
	}
	consumer, err := r.js.CreateConsumer(ctx, r.stream, config)
	if err != nil {
		return jetStreamAnswer(err)
	}
	r.consumer, r.name, r.delivered = consumer, config.Name, 0
	return nil
}

// Next answers up to max messages the reader holds, in stream order from where the last call ended,
// and the count of messages under the filter still to come after them, and waits for none: one
// pull that asks the consumer for what it holds now (no_wait). A pull that takes none answers the
// consumer's pending count, read from the server (CONSUMER.INFO). The count is the server's when it
// is asked: a message stored a moment before may not be counted yet.
//
// Next never skips a stream message: a gap in its consumer's delivery sequence is a delivery the
// reader lost, so it deletes the consumer and makes a new one from just after the last message it
// answered, and goes on there. The messages it answers are those before the gap, with the new
// consumer's pending count; where the gap came first, it pulls once from the new consumer.
//
// A no-responder before any delivery, or on the empty pull's pending-count read, is retried on the
// same consumer after pullRetryWait: its request route may not be available yet. No other failure,
// or failed pull that already took a delivery, is retried. ctx bounds the whole call; one carrying
// no deadline is bounded by the client's request wait (jetStreamWait).
func (r *Reader) Next(ctx context.Context, max int) ([]SubjectMessage, uint64, error) {
	if answer := r.client.readerReads.Load(); answer != nil {
		return (*answer)(ReaderRead{Stream: r.stream, Filter: r.filter, Start: r.next, Max: max}, func() ([]SubjectMessage, uint64, error) {
			return r.nextBatch(ctx, max)
		})
	}
	return r.nextBatch(ctx, max)
}

func (r *Reader) nextBatch(ctx context.Context, max int) ([]SubjectMessage, uint64, error) {
	named := func(err error) error {
		return fmt.Errorf("bus: read stream %s under %s from %d: %w", r.stream, r.filter, r.next, err)
	}
	if max <= 0 {
		return nil, 0, named(fmt.Errorf("a read of %d messages", max))
	}
	ctx, cancel := r.client.requestBound(ctx)
	defer cancel()
	for restarted := false; ; restarted = true {
		messages, pending, lost, err := r.pull(ctx, max)
		if err != nil {
			return nil, 0, named(err)
		}
		if lost {
			if err := r.restart(ctx); err != nil {
				return nil, 0, named(err)
			}
			if len(messages) == 0 && !restarted {
				continue
			}
			pending = r.consumer.CachedInfo().NumPending
			return messages, pending, nil
		}
		if len(messages) == 0 {
			for {
				info, err := r.consumer.Info(ctx)
				if err == nil {
					pending = info.NumPending
					break
				}
				if !errors.Is(err, nats.ErrNoResponders) {
					return nil, 0, named(jetStreamAnswer(err))
				}
				if err := r.client.ownClock().Sleep(ctx, pullRetryWait); err != nil {
					return nil, 0, named(err)
				}
			}
		}
		return messages, pending, nil
	}
}

// pull retries only a no-responder that took no delivery. A failed partial batch has already
// advanced the consumer and the reader's cursor, so retrying it would skip the messages it took.
func (r *Reader) pull(ctx context.Context, max int) ([]SubjectMessage, uint64, bool, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, 0, false, err
		}
		messages, pending, lost, err := r.pullOnce(ctx, max)
		if !errors.Is(err, nats.ErrNoResponders) || len(messages) != 0 {
			return messages, pending, lost, err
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
	batch, err := r.consumer.FetchNoWait(max)
	if err != nil {
		return nil, 0, false, Reconnecting(err)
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
					return messages, pending, false, Reconnecting(err)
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
func (r *Reader) restart(ctx context.Context) error {
	if err := r.deleteConsumer(ctx); err != nil {
		return err
	}
	return r.open(ctx)
}

// Close deletes the reader's consumer. A consumer the server already removed, at its inactivity
// limit, counts as deleted. ctx bounds the delete; one carrying no deadline is bounded by the
// client's request wait (jetStreamWait).
func (r *Reader) Close(ctx context.Context) error {
	if err := r.deleteConsumer(ctx); err != nil {
		return fmt.Errorf("bus: close the reader %s of stream %s: %w", r.name, r.stream, err)
	}
	return nil
}

// deleteConsumer deletes the reader's consumer, and counts one the server no longer holds as
// deleted.
func (r *Reader) deleteConsumer(ctx context.Context) error {
	err := r.js.DeleteConsumer(ctx, r.stream, r.name)
	if err != nil && !errors.Is(err, jetstream.ErrConsumerNotFound) {
		return jetStreamAnswer(err)
	}
	return nil
}
