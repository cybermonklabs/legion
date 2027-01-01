package bus

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/synadia-io/orbit.go/jetstreamext"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/natsversion"
)

// MaxBatchMessages is the most items PublishBatchAsync sends as one fast batch: a longer run is
// answered with a *BatchStopError before anything is sent.
const MaxBatchMessages = 1000

// BatchOutcome is what one fast batch came to. Sent is how many messages the bus handed to NATS, and
// Stored the prefix that the stream's answers cover: the highest flow-control place, or a commit's
// count. Err is nil exactly when the commit's count covers every item. Gate orders what decided
// whether the batch could go, higher for a later one on its client: the gate's read, whose number its
// cached answers keep, or the server's own answer to the batch, a commit covering every item or a
// refusal of fast batches (10205), which takes the next number as the bus reads it, before any answer,
// log or observer of it. It is 0 where nothing decided.
type BatchOutcome struct {
	Sent   int
	Stored int
	Err    error
	Gate   uint64
}

// BatchSends is one fast batch's answers, as PublishBatchAsync gives them. An item's answer is nil
// once the bus read the stream's acknowledgement covering it before the window stopped
// (Sender.Stop). Past what was covered, it is given once the batch has ended, which can be before
// the answer to its first message: as BatchItemAnswer reads the batch's outcome, or, where the
// window stopped before the batch's end, ErrWindowStopped for an item the batch handed off and
// ErrUnsent wrapping ErrWindowStopped for one it never did. Answers holds one channel for each item,
// given once, and Outcome gives the whole batch's outcome once, for counting.
type BatchSends struct {
	Answers []<-chan error
	Outcome <-chan BatchOutcome
}

// BatchItem is one message of a fast batch: the stream stores Item on Subject under the storage id
// of MsgID, as PublishStoredAsync does for a single send with no KeptCopyIdentity.
type BatchItem struct {
	Subject string
	Item    contracts.Envelope
	MsgID   string
}

type fastPublisher interface {
	AddMsg(msg *nats.Msg, opts ...jetstreamext.BatchMsgOpt) (*jetstreamext.FastPubAck, error)
	CommitMsg(ctx context.Context, msg *nats.Msg, opts ...jetstreamext.BatchMsgOpt) (*jetstreamext.BatchAck, error)
	Close(ctx context.Context) (*jetstreamext.BatchAck, error)
	IsClosed() bool
}

func newOrbitFastPublisher(js jetstream.JetStream, opts ...jetstreamext.FastPublisherOpt) (fastPublisher, error) {
	return jetstreamext.NewFastPublisher(js, opts...)
}

// BatchItemAnswer is the answer the item at index of a fast batch takes from the batch's outcome:
// nil below what the stream's answers covered (Stored); past what was handed to NATS (Sent),
// ErrUnsent wrapping the outcome's Err, or ErrBatchStopped where Err is nil; else the outcome's
// Err, or ErrBatchStopped where Err is nil.
func BatchItemAnswer(index int, outcome BatchOutcome) error {
	cause := outcome.Err
	if cause == nil {
		cause = ErrBatchStopped
	}
	switch {
	case index < outcome.Stored:
		return nil
	case index >= outcome.Sent:
		return unsentBy(cause)
	}
	return cause
}

func (w *window) batchAnswers(n int) (BatchSends, []*answerSlot, func(BatchOutcome)) {
	answers := w.answers.batchSlots(n)
	sends := BatchSends{Answers: make([]<-chan error, n)}
	for i, answer := range answers {
		sends.Answers[i] = answer.answer
	}
	outcome := make(chan BatchOutcome, 1)
	sends.Outcome = outcome
	return sends, answers, func(answered BatchOutcome) {
		w.answers.endBatch(answers, answered)
		outcome <- answered
	}
}

var (
	// ErrBatchStopped is matched by every *BatchStopError: the stream stopped the batch, or the bus
	// sent none of it. The items past Stored go again at once, one at a time.
	ErrBatchStopped = errors.New("bus: the fast batch stopped")
	// ErrStreamTakesNoBatch is the gate's read of allow_batched off, or the server's 10205.
	ErrStreamTakesNoBatch = errors.New("bus: the stream does not allow fast batches")
	// ErrServerTakesNoBatch is the gate's read of a server before 2.14.0.
	ErrServerTakesNoBatch = errors.New("bus: the server is older than nats-server 2.14")
	// ErrSharedInboxTakesNoBatch is the refusal of every batch of a reply path whose inbox is under
	// _INBOX. (DialReplyPath).
	ErrSharedInboxTakesNoBatch = errors.New("bus: a session can answer on an inbox under _INBOX., so no fast batch goes from it")
	// ErrBatchSubjectTooLong refuses an item whose subject fits a single publish's reply but not a batch's.
	ErrBatchSubjectTooLong = errors.New("bus: the subject leaves a batch message's reply no room")
)

// BatchStopError is a stopped batch. It has no Unwrap, so no stop matches ErrRefused or ErrTooLarge,
// which a caller reads as a send's own refusal; Cause is read through the field.
type BatchStopError struct{ Cause error }

func (e *BatchStopError) Error() string { return fmt.Sprintf("%s: %v", ErrBatchStopped, e.Cause) }

func (e *BatchStopError) Is(target error) bool { return target == ErrBatchStopped }

// BatchesNotAllowed reports a stop because the stream or its server takes no fast batch, read by the
// gate or answered by the stream to a message of the batch.
func (e *BatchStopError) BatchesNotAllowed() bool {
	return errors.Is(e.Cause, ErrStreamTakesNoBatch) || errors.Is(e.Cause, ErrServerTakesNoBatch)
}

func (w *window) payloadLimit() int64 {
	w.payloadMu.Lock()
	defer w.payloadMu.Unlock()
	life := w.lifeEnded()
	if life == nil || !lifeCurrent(life) {
		return w.client.payloadLimit(context.Background())
	}
	if w.payloadKnown {
		return w.payloadMax
	}
	limit, answered := w.client.payloadLimitOf(context.Background(), w.conn)
	if answered && limit > 0 && lifeCurrent(life) {
		w.payloadMax, w.payloadKnown = limit, true
	}
	return limit
}

func (w *window) pinFitting(stop context.Context, msg *nats.Msg, laterCopy bool) error {
	limit := w.payloadLimit()
	if err := w.checkSend(msg, laterCopy, limit); err != nil {
		return err
	}
	if err := w.pinToSend(stop); err != nil {
		return unsentBy(err)
	}
	if pinned := w.payloadLimit(); pinned != limit {
		return w.checkSend(msg, laterCopy, pinned)
	}
	return nil
}

func (w *window) checkSend(msg *nats.Msg, laterCopy bool, limit int64) error {
	refused := windowSendTooLarge(msg, laterCopy, limit)
	w.afterSizeCheckForTest()
	if refused == nil {
		return nil
	}
	if err := w.expired(); err != nil {
		return unsentBy(err)
	}
	if lost := w.pinLost(); lost != nil {
		return unsentBy(lost)
	}
	return refused
}

func (c *Client) batchRefusal(msg *nats.Msg, limit int64) error {
	if err := c.lineFits(msg, asyncReply); err != nil {
		return err
	}
	if err := windowSendTooLarge(msg, false, limit); err != nil {
		return err
	}
	if c.lineFits(msg, batchReply) != nil {
		return fmt.Errorf("%w: a subject of %d bytes", ErrBatchSubjectTooLong, len(msg.Subject))
	}
	return nil
}

// BatchRefusals pins the window to its connection first, so the max payload it reads is that of the
// connection the window's sends go out on. Its second result is the window's refusal, answered
// once with no refusal of any item, wrapped in ErrUnsent: a deadline passed, a pin that fails, the
// window's stop (ErrWindowStopped), its fence (ErrReplyPathShut) or, once an item is refused, the
// loss of the pinned connection (window.pinLost). While the window is open, it
// answers for each item the refusal a window send of it on its Subject would meet there before
// anything is sent (that subject, whether the stream captures it, the coordinates a keyed copy on a
// kept lane needs and no batch item carries, its protocol line with a send's reply, its size with
// its headers, the storage id derived from its MsgID among them); else ErrBatchSubjectTooLong where a batch message's
// longer reply would take its protocol line past the server's limit, which is no refusal of the
// item but of its place in a batch: it goes alone; else nil. It sends nothing.
func (w *window) BatchRefusals(items []BatchItem) ([]error, error) {
	refuse := func(err error) ([]error, error) {
		if w.answers.isStopped() {
			err = ErrWindowStopped
		}
		return nil, unsentBy(err)
	}
	if err := w.refusedAfterStop(); err != nil {
		return refuse(err)
	}
	if err := w.expired(); err != nil {
		return refuse(err)
	}
	if err := w.pinToSend(context.Background()); err != nil {
		return refuse(err)
	}
	if err := w.closed(); err != nil {
		return refuse(err)
	}
	refusals := make([]error, len(items))
	limit := w.payloadLimit()
	for i, item := range items {
		msg, err := w.client.messageOn(item.Subject, item.Item, item.MsgID, nil)
		if err == nil {
			err = w.client.batchRefusal(msg, limit)
		}
		if err != nil {
			if lost := w.pinLost(); lost != nil {
				return refuse(lost)
			}
		}
		refusals[i] = err
	}
	return refusals, nil
}

// PublishBatchAsync sends items in their order as one JetStream fast batch on a goroutine of its
// own. Each item answers nil on Answers as the batch reads the stream's acknowledgement covering
// it, a flow-control answer's or the commit's, or the close's of a batch that stopped. Every other
// item answers once the batch has ended, its close included, as BatchItemAnswer reads the outcome:
// the batch's Err, or ErrBatchStopped where Err is nil, wrapped in ErrUnsent for an item the batch
// never handed off. The outcome comes once, after every item's answer. ctx's end, the window's
// stop, or the loss of its connection stops the batch: nothing is handed off after it, and the
// batch's wait ends, for the answer to its first message or for its commit's. Each of the two also
// ends after publishAcknowledgementTimeout, and the window's deadline ends the first alone, once it
// has passed as the wait last read it: a deadline that moves earlier meanwhile ends it no sooner. The
// first wait's end still waits until that message is written or refused, which a reconnect can hold
// back through a dial and a handshake. Once the
// window has stopped, no answer the batch reads decides an item: each item without an answer then
// answers ErrWindowStopped where the batch handed it off and ErrUnsent wrapping ErrWindowStopped
// where it never did, and the outcome keeps what the batch came to, for counting. A batch whose
// item BatchRefusals refuses, ErrBatchSubjectTooLong included, stops with nothing sent
// (*BatchStopError). A batch asked of a stopped window answers ErrUnsent wrapping ErrWindowStopped
// for each item as the call returns, with nothing sent, and one asked of a window whose pinned
// connection was lost, before any item is checked or by the time one is refused, answers ErrUnsent
// wrapping ErrUnavailable so. The publisher's AckTimeout is a second longer than the bound of the
// two waits, so a lost answer ends on that bound and not on orbit.go's unexported timeout.
func (w *window) PublishBatchAsync(ctx context.Context, items []BatchItem) BatchSends {
	return w.publishBatchWithin(context.Background(), ctx, items)
}

func (w *window) publishBatchWithin(stop, ctx context.Context, items []BatchItem) BatchSends {
	sends, answers, give := w.batchAnswers(len(items))
	refuse := func(err error) BatchSends {
		give(BatchOutcome{Err: err})
		return sends
	}
	refuseItem := func(err error) BatchSends {
		if lost := w.pinLost(); lost != nil {
			return refuse(lost)
		}
		return refuse(&BatchStopError{Cause: err})
	}
	if err := w.refusedAfterStop(); err != nil {
		return refuse(err)
	}
	if w.sharedInbox {
		return refuse(&BatchStopError{Cause: ErrSharedInboxTakesNoBatch})
	}
	if err := w.expired(); err != nil {
		return refuse(err)
	}
	if err := w.pinLost(); err != nil {
		return refuse(err)
	}
	if len(items) < 2 || len(items) > MaxBatchMessages {
		return refuse(&BatchStopError{Cause: fmt.Errorf("a fast batch needs between 2 and %d messages", MaxBatchMessages)})
	}
	messages := make([]*nats.Msg, len(items))
	limit := w.payloadLimit()
	for i, item := range items {
		msg, err := w.client.messageOn(item.Subject, item.Item, item.MsgID, nil)
		if err == nil {
			err = w.client.batchRefusal(msg, limit)
		}
		if err != nil {
			return refuseItem(err)
		}
		messages[i] = msg
	}
	if err := w.pinToSend(ctx); err != nil {
		return refuse(err)
	}
	if pinned := w.payloadLimit(); pinned != limit {
		for _, msg := range messages {
			if err := windowSendTooLarge(msg, false, pinned); err != nil {
				return refuseItem(err)
			}
		}
	}
	sending := retainRequest(ctx, w.conn)
	if sending.refused {
		return refuse(w.publishRefusal(nats.ErrConnectionClosed, messages[0]))
	}
	batchCtx, end, started := w.answers.batch(ctx)
	if !started {
		sending.returned()
		return refuse(ErrWindowStopped)
	}
	run := &batchRun{sender: stop, slots: answers}
	var finished sync.Once
	run.finish = func(outcome BatchOutcome) {
		finished.Do(func() {
			defer end()
			w.answers.endRun(run)
			give(outcome)
		})
	}
	w.answers.startRun(run)
	go func() {
		defer sending.returned()
		run.finish(w.publishBatch(sending.context(batchCtx), messages, run))
	}()
	return sends
}

func (w *window) batchGate(ctx context.Context) (uint64, error) {
	c := w.client
	c.batchVersionMu.Lock()
	if c.batchVersionLife != w.lifeEnded() || c.batchVersion == "" {
		readCtx, cancel := context.WithTimeout(ctx, ConnLockWait)
		got, answered := readWithin(readCtx, w.conn, func() string { return c.batchGateVersion(readCtx, w.conn) })
		cancel()
		if !answered || got == "" {
			c.batchVersionMu.Unlock()
			return 0, ErrNoServerVersion
		}
		c.batchVersionLife, c.batchVersion, c.batchVersionRead = w.lifeEnded(), got, c.batchGateReads.Add(1)
	}
	version, versionRead := c.batchVersion, c.batchVersionRead
	c.batchVersionMu.Unlock()
	if !takesFastBatch(version) {
		return versionRead, ErrServerTakesNoBatch
	}
	w.batchGateMu.Lock()
	defer w.batchGateMu.Unlock()
	if !w.batchGateSet {
		readCtx, cancel := c.publishAcknowledgementClock.WithTimeout(ctx, publishAcknowledgementTimeout)
		served, err := readStreamServed(readCtx, w.conn, Stream)
		cancel()
		eventline.APIError("window.batchGate", "STREAM.INFO", err)
		if err != nil && ctx.Err() != nil {
			return 0, err
		}
		switch {
		case err != nil:
			w.batchGateErr = err
		case !served.settings.allowBatched:
			w.batchGateErr = ErrStreamTakesNoBatch
		}
		if err == nil {
			w.batchGateRead = c.batchGateReads.Add(1)
		}
		w.batchGateSet = true
	}
	return w.batchGateRead, w.batchGateErr
}

func takesFastBatch(version string) bool {
	major, minor, patch, prerelease, ok := natsversion.Parse(version)
	return ok && (major > 2 || (major == 2 && (minor > 14 || (minor == 14 && (patch > 0 || !prerelease)))))
}
