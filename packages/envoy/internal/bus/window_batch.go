package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/synadia-io/orbit.go/jetstreamext"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/natsversion"
)

// MaxBatchMessages is the most items PublishBatchAsync sends as one fast batch: a longer run is
// answered with a *BatchStopError before anything is sent.
const MaxBatchMessages = 1000

// BatchItem is one message of a fast batch.
type BatchItem struct {
	Item  contracts.Envelope
	MsgID string // its Nats-Msg-Id; "" is StoredMsgID(Item)
}

// BatchOutcome is what one fast batch came to.
type BatchOutcome struct {
	Sent   int   // messages handed to NATS; 0 where the bus sent none of the batch
	Stored int   // the prefix the stream's answers cover: the highest flow-control place, or a commit's count
	Err    error // nil exactly when the commit's count covers every item
}

var (
	// ErrBatchStopped is matched by every *BatchStopError: the stream stopped the batch, or the bus
	// sent none of it. The items past Stored go again at once, one at a time.
	ErrBatchStopped = errors.New("bus: the fast batch stopped")
	// ErrStreamTakesNoBatch is the gate's read of allow_batched off, or the server's 10205.
	ErrStreamTakesNoBatch = errors.New("bus: the stream does not allow fast batches")
	// ErrServerTakesNoBatch is the gate's read of a server before 2.14.0.
	ErrServerTakesNoBatch = errors.New("bus: the server is older than nats-server 2.14")
)

// BatchStopError is a stopped batch. It has no Unwrap, so no stop matches ErrRefused or ErrTooLarge,
// which a caller reads as a send's own refusal; Cause is read through the field.
type BatchStopError struct{ Cause error }

func (e *BatchStopError) Error() string { return fmt.Sprintf("%s: %v", ErrBatchStopped, e.Cause) }

func (e *BatchStopError) Is(target error) bool { return target == ErrBatchStopped }

// BatchesNotAllowed reports a stop the gate made: the stream or its server takes no fast batch.
func (e *BatchStopError) BatchesNotAllowed() bool {
	return errors.Is(e.Cause, ErrStreamTakesNoBatch) || errors.Is(e.Cause, ErrServerTakesNoBatch)
}

func (w *window) payloadLimit() int64 {
	w.payloadMu.Lock()
	defer w.payloadMu.Unlock()
	if w.payloadKnown {
		return w.payloadMax
	}
	life := w.lifeEnded()
	if life == nil || !lifeCurrent(life) {
		return w.client.payloadLimit()
	}
	limit, answered := w.client.payloadLimitOf(w.conn)
	if answered && limit > 0 && lifeCurrent(life) {
		w.payloadMax, w.payloadKnown = limit, true
	}
	return limit
}

func (w *window) checkSend(msg *nats.Msg) error {
	return payloadTooLarge(int64(MessageBytes(msg)), w.payloadLimit())
}

func batchMessage(item BatchItem) (*nats.Msg, error) {
	if err := checkSubject(item.Item.Topic); err != nil {
		return nil, err
	}
	if !StreamCaptures(item.Item.Topic) {
		return nil, fmt.Errorf("bus: %w: %q", ErrNotCaptured, item.Item.Topic)
	}
	body, err := json.Marshal(item.Item)
	if err != nil {
		return nil, err
	}
	id := item.MsgID
	if id == "" {
		id = StoredMsgID(item.Item)
	}
	return &nats.Msg{Subject: item.Item.Topic, Data: body, Header: windowHeader(id)}, nil
}

// BatchRefusals answers, for each item, the refusal a window send of it would meet before anything
// is sent (the window's deadline, its subject, the topic the stream captures, its size with its
// headers under its own MsgID), or nil. It sends nothing and pins nothing.
func (w *window) BatchRefusals(items []BatchItem) []error {
	refusals := make([]error, len(items))
	deadline := w.expired()
	var limit int64
	var read bool
	for i, item := range items {
		if deadline != nil {
			refusals[i] = deadline
			continue
		}
		msg, err := batchMessage(item)
		if err == nil {
			if !read {
				limit, read = w.payloadLimit(), true
			}
			err = payloadTooLarge(int64(MessageBytes(msg)), limit)
		}
		refusals[i] = err
	}
	return refusals
}

// PublishBatchAsync sends items in their order as one JetStream fast batch on a goroutine of its
// own, and answers its outcome once on the channel. ctx's end stops the batch: nothing is handed off
// after it, and the commit's wait ends.
func (w *window) PublishBatchAsync(ctx context.Context, items []BatchItem) <-chan BatchOutcome {
	outcome := make(chan BatchOutcome, 1)
	refuse := func(err error) <-chan BatchOutcome {
		outcome <- BatchOutcome{Err: err}
		return outcome
	}
	if err := w.expired(); err != nil {
		return refuse(err)
	}
	if len(items) < 2 || len(items) > MaxBatchMessages {
		return refuse(&BatchStopError{Cause: fmt.Errorf("a fast batch needs between 2 and %d messages", MaxBatchMessages)})
	}
	messages := make([]*nats.Msg, len(items))
	limit := w.payloadLimit()
	for i, item := range items {
		msg, err := batchMessage(item)
		if err == nil {
			err = payloadTooLarge(int64(MessageBytes(msg)), limit)
		}
		if err != nil {
			return refuse(&BatchStopError{Cause: err})
		}
		messages[i] = msg
	}
	if err := w.pinToSend(); err != nil {
		return refuse(err)
	}
	if pinned := w.payloadLimit(); pinned != limit {
		for _, msg := range messages {
			if err := payloadTooLarge(int64(MessageBytes(msg)), pinned); err != nil {
				return refuse(&BatchStopError{Cause: err})
			}
		}
	}
	go func() { outcome <- w.publishBatch(ctx, messages) }()
	return outcome
}

func (w *window) publishBatch(parent context.Context, messages []*nats.Msg) (outcome BatchOutcome) {
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	life := w.lifeEnded()
	signal := w.client.refusalSignal()
	sentAt := time.Now()
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-life:
				cancel(ErrUnavailable)
				return
			case <-signal:
				signal = w.client.refusalSignal()
				for _, msg := range messages {
					if denied := w.client.deniedPublish(msg.Subject, sentAt); denied != nil {
						cancel(&BatchStopError{Cause: denied})
						return
					}
				}
			}
		}
	}()
	check := func() error {
		if !w.current() {
			return fmt.Errorf("bus: %w: the window's connection was lost or reconnected during its fast batch", ErrUnavailable)
		}
		if err := w.expired(); err != nil {
			return err
		}
		return context.Cause(ctx)
	}
	wait := publishAcknowledgementTimeout
	if err := w.batchGate(ctx, wait); err != nil {
		if own := check(); own != nil {
			outcome.Err = own
		} else {
			outcome.Err = &BatchStopError{Cause: err}
		}
		return outcome
	}
	if err := check(); err != nil {
		outcome.Err = err
		return outcome
	}
	jsWait := w.client.jetStreamDefaultTimeout
	if jsWait <= 0 {
		jsWait = w.client.jetStreamWait()
	}
	js, err := jetstream.New(w.conn, jetstream.WithDefaultTimeout(max(jsWait, wait)))
	if err != nil {
		outcome.Err = &BatchStopError{Cause: err}
		return outcome
	}
	var reportedMu sync.Mutex
	var reported error
	publisher, err := jetstreamext.NewFastPublisher(js,
		jetstreamext.FastPublishFlowControl{AckTimeout: wait + time.Second, MaxOutstandingAcks: uint16(len(messages))},
		jetstreamext.WithFastPublisherErrorHandler(func(err error) {
			reportedMu.Lock()
			defer reportedMu.Unlock()
			if reported == nil {
				reported = err
			}
		}))
	if err != nil {
		outcome.Err = &BatchStopError{Cause: err}
		return outcome
	}
	defer func() {
		if outcome.Err == nil || outcome.Sent == 0 || publisher.IsClosed() {
			return
		}
		if w.current() {
			closeCtx, closeCancel := context.WithTimeout(context.Background(), wait)
			ack, _ := publisher.Close(closeCtx)
			closeCancel()
			if ack != nil {
				outcome.Stored = max(outcome.Stored, min(len(messages), int(ack.BatchSize)))
			}
			if publisher.IsClosed() {
				return
			}
		}
		go w.closeOnNextLife(publisher, wait)
	}()
	for i, msg := range messages {
		if err := check(); err != nil {
			outcome.Err = err
			return outcome
		}
		if publisher.IsClosed() {
			err = jetstreamext.ErrBatchClosed
			break
		}
		began := time.Now()
		outcome.Sent++
		if i < len(messages)-1 {
			var ack *jetstreamext.FastPubAck
			ack, err = publisher.AddMsg(msg)
			if ack != nil {
				outcome.Stored = max(outcome.Stored, int(ack.AckSequence))
				if i == 0 {
					w.client.observeAcknowledgedSend(time.Since(began))
				}
			}
		} else {
			commitCtx, commitCancel := w.batchAckContext(ctx)
			var ack *jetstreamext.BatchAck
			ack, err = publisher.CommitMsg(commitCtx, msg)
			commitCancel()
			if ack != nil {
				outcome.Stored = max(outcome.Stored, min(len(messages), int(ack.BatchSize)))
				w.client.observeAcknowledgedSend(time.Since(began))
				if ack.BatchSize != uint64(len(messages)) {
					err = fmt.Errorf("commit covered %d of %d messages", ack.BatchSize, len(messages))
				}
			}
		}
		if err != nil {
			if (i == 0 && !publisher.IsClosed()) || errors.Is(err, jetstreamext.ErrBatchClosed) ||
				strings.Contains(err.Error(), "publish failed:") || strings.Contains(err.Error(), "commit failed:") {
				outcome.Sent--
			}
			break
		}
	}
	if err == nil && outcome.Stored == len(messages) {
		return outcome
	}
	if !w.current() {
		outcome.Err = fmt.Errorf("bus: %w: the window's connection was lost or reconnected during its fast batch", ErrUnavailable)
		return outcome
	}
	if ended := context.Cause(ctx); ended != nil {
		outcome.Err = ended
		return outcome
	}
	reportedMu.Lock()
	cause := reported
	reportedMu.Unlock()
	if cause != nil {
		w.client.log().Warn("bus: the stream reported a fast batch error", "sent", outcome.Sent, "stored", outcome.Stored, "error", cause)
	}
	if errors.Is(err, nats.ErrMaxPayload) {
		cause = w.unsent(err, messages[min(outcome.Sent, len(messages)-1)])
	} else if unsent := w.unsent(err, messages[0]); errors.Is(unsent, ErrUnavailable) {
		outcome.Err = unsent
		return outcome
	}
	if errors.Is(err, jetstreamext.ErrFastBatchNotEnabled) || errors.Is(cause, jetstreamext.ErrFastBatchNotEnabled) {
		cause = ErrStreamTakesNoBatch
	}
	if cause == nil {
		cause = err
	}
	if errors.Is(err, jetstreamext.ErrFastBatchUnknownID) || errors.Is(err, nats.ErrNoResponders) || errors.Is(err, context.DeadlineExceeded) || (err != nil && strings.Contains(err.Error(), "ack timeout")) {
		outcome.Err = fmt.Errorf("bus: %w: %v", ErrNotAcknowledged, err)
	} else {
		outcome.Err = &BatchStopError{Cause: cause}
	}
	return outcome
}

func (w *window) closeOnNextLife(publisher jetstreamext.FastPublisher, wait time.Duration) {
	_ = waitWhileConnecting(context.Background(), w.conn)
	if w.conn.IsClosed() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	_, _ = publisher.Close(ctx)
}

// batchAckContext bounds a commit's wait on the client's acknowledgement clock where a test set one,
// and on the wall clock otherwise. publishBatch sets the publisher's AckTimeout past it, so a lost
// commit answer ends on this deadline rather than on orbit.go's unexported timeout.
func (w *window) batchAckContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if w.client.customAcknowledgementClock() {
		return w.client.publishAcknowledgementClock.WithTimeout(ctx, publishAcknowledgementTimeout)
	}
	return context.WithTimeout(ctx, publishAcknowledgementTimeout)
}

func (w *window) batchGate(ctx context.Context, wait time.Duration) error {
	c := w.client
	c.batchVersionMu.Lock()
	if c.batchVersionLife != w.lifeEnded() || c.batchVersion == "" {
		readCtx, cancel := context.WithTimeout(ctx, ConnLockWait)
		type answer struct {
			version string
			err     error
		}
		got, answered := readWithin(readCtx, func() answer {
			if c.connectedVersion != nil {
				version, err := c.connectedVersion(readCtx, w.conn)
				return answer{version, err}
			}
			return answer{version: w.conn.ConnectedServerVersion()}
		})
		cancel()
		if !answered || got.err != nil || got.version == "" {
			c.batchVersionMu.Unlock()
			if got.err != nil {
				return got.err
			}
			return ErrNoServerVersion
		}
		c.batchVersionLife, c.batchVersion = w.lifeEnded(), got.version
	}
	version := c.batchVersion
	c.batchVersionMu.Unlock()
	major, minor, patch, prerelease, ok := natsversion.Parse(version)
	if !ok || major < 2 || (major == 2 && (minor < 14 || (minor == 14 && patch == 0 && prerelease))) {
		return ErrServerTakesNoBatch
	}
	w.batchGateMu.Lock()
	defer w.batchGateMu.Unlock()
	if !w.batchGateSet {
		readCtx, cancel := context.WithTimeout(ctx, wait)
		served, err := readStreamServed(readCtx, w.conn, Stream)
		cancel()
		if err != nil && ctx.Err() != nil {
			return err
		}
		switch {
		case err != nil:
			w.batchGateErr = err
		case !served.settings.allowBatched:
			w.batchGateErr = ErrStreamTakesNoBatch
		}
		w.batchGateSet = true
	}
	return w.batchGateErr
}
