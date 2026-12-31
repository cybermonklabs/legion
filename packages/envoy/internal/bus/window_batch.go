package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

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

// BatchOutcome is what one fast batch came to.
type BatchOutcome struct {
	Sent   int    // messages handed to NATS; 0 where the bus sent none of the batch
	Stored int    // the prefix the stream's answers cover: the highest flow-control place, or a commit's count
	Err    error  // nil exactly when the commit's count covers every item
	Gate   uint64 // the order of what decided whether the batch could go, higher for a later one on its client: the gate's read, whose number its cached answers keep, or the server's own answer to the batch, a commit covering every item or a refusal of fast batches (10205), which takes the next as the bus reads it, before any answer, log or observer of it; 0 where nothing decided
}

// BatchSends is one fast batch's answers, as PublishBatchAsync gives them. An item's answer is nil
// once the bus read the stream's acknowledgement covering it before the window stopped
// (Sender.Stop). Past what was covered, it is given once the batch has ended: as BatchItemAnswer
// reads the batch's outcome, or, where the window stopped before the batch's end, ErrWindowStopped
// for an item the batch handed off and ErrUnsent wrapping ErrWindowStopped for one it never did.
type BatchSends struct {
	Answers []<-chan error      // one per item, given once
	Outcome <-chan BatchOutcome // the whole batch, once, for counting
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
		return w.client.payloadLimit()
	}
	if w.payloadKnown {
		return w.payloadMax
	}
	limit, answered := w.client.payloadLimitOf(w.conn)
	if answered && limit > 0 && lifeCurrent(life) {
		w.payloadMax, w.payloadKnown = limit, true
	}
	return limit
}

func (w *window) pinFitting(msg *nats.Msg, laterCopy bool) error {
	limit := w.payloadLimit()
	if err := w.checkSend(msg, laterCopy, limit); err != nil {
		return err
	}
	if err := w.pinToSend(); err != nil {
		return unsentBy(err)
	}
	if pinned := w.payloadLimit(); pinned != limit {
		return w.checkSend(msg, laterCopy, pinned)
	}
	return nil
}

func (w *window) checkSend(msg *nats.Msg, laterCopy bool, limit int64) error {
	refused := windowSendTooLarge(msg, laterCopy, limit)
	if refused == nil {
		return nil
	}
	if lost := w.pinLost(); lost != nil {
		return unsentBy(lost)
	}
	return refused
}

func (c *Client) batchMessage(item contracts.Envelope) (*nats.Msg, error) {
	if err := checkSubject(item.Topic); err != nil {
		return nil, err
	}
	if !StreamCaptures(item.Topic) {
		return nil, fmt.Errorf("bus: %w: %q", ErrNotCaptured, item.Topic)
	}
	body, err := json.Marshal(item)
	if err != nil {
		return nil, err
	}
	header, err := c.envelopeHeader(item.Topic, item, StoredMsgID(item), nil, windowHeader())
	if err != nil {
		return nil, err
	}
	return &nats.Msg{Subject: item.Topic, Data: body, Header: header}, nil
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
// answers for each item the refusal a window send of it would meet there before anything is sent
// (its subject, the topic the stream captures, the coordinates a keyed copy on a kept lane needs
// and no batch item carries, its protocol line with a send's reply, its size with its headers, the
// storage id derived from its StoredMsgID among them); else ErrBatchSubjectTooLong where a batch message's
// longer reply would take its protocol line past the server's limit, which is no refusal of the
// item but of its place in a batch: it goes alone; else nil. It sends nothing.
func (w *window) BatchRefusals(items []contracts.Envelope) ([]error, error) {
	refuse := func(err error) ([]error, error) {
		if w.answers.isStopped() {
			err = ErrWindowStopped
		}
		return nil, unsentBy(err)
	}
	if w.answers.isStopped() {
		return refuse(ErrWindowStopped)
	}
	if err := w.expired(); err != nil {
		return refuse(err)
	}
	if err := w.pinToSend(); err != nil {
		return refuse(err)
	}
	if err := w.closed(); err != nil {
		return refuse(err)
	}
	refusals := make([]error, len(items))
	limit := w.payloadLimit()
	for i, item := range items {
		msg, err := w.client.batchMessage(item)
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
// never handed off. The outcome comes once, after every item's answer. ctx's end, or the window's
// stop, stops the batch: nothing is handed off after it, and the commit's wait ends. Once the
// window has stopped, no answer the batch reads decides an item: each item without an answer then
// answers ErrWindowStopped where the batch handed it off and ErrUnsent wrapping ErrWindowStopped
// where it never did, and the outcome keeps what the batch came to, for counting. A batch whose
// item BatchRefusals refuses, ErrBatchSubjectTooLong included, stops with nothing sent
// (*BatchStopError). A batch asked of a stopped window answers ErrUnsent wrapping ErrWindowStopped
// for each item as the call returns, with nothing sent, and one asked of a window whose pinned
// connection was lost, before any item is checked or by the time one is refused, answers ErrUnsent
// wrapping ErrUnavailable so.
func (w *window) PublishBatchAsync(ctx context.Context, items []contracts.Envelope) BatchSends {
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
	if w.answers.isStopped() {
		return refuse(ErrWindowStopped)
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
		msg, err := w.client.batchMessage(item)
		if err == nil {
			err = w.client.batchRefusal(msg, limit)
		}
		if err != nil {
			return refuseItem(err)
		}
		messages[i] = msg
	}
	if err := w.pinToSend(); err != nil {
		return refuse(err)
	}
	if pinned := w.payloadLimit(); pinned != limit {
		for _, msg := range messages {
			if err := windowSendTooLarge(msg, false, pinned); err != nil {
				return refuseItem(err)
			}
		}
	}
	batchCtx, end, started := w.answers.batch(ctx)
	if !started {
		return refuse(ErrWindowStopped)
	}
	go func() {
		defer end()
		give(w.publishBatch(batchCtx, messages, answers))
	}()
	return sends
}

func (w *window) publishBatch(parent context.Context, messages []*nats.Msg, answers []*answerSlot) (outcome BatchOutcome) {
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	covered := 0
	cover := func() {
		if stored := min(outcome.Stored, len(answers)); stored > covered {
			w.answers.cover(answers[covered:stored])
			covered = stored
		}
	}
	life := w.lifeEnded()
	var subjects []string
	for _, msg := range messages {
		if !slices.Contains(subjects, msg.Subject) {
			subjects = append(subjects, msg.Subject)
		}
	}
	sent := w.client.openSend(w.conn, false, subjects, nil)
	wrote, closing := false, false
	defer func() {
		if !closing {
			sent.end(!wrote || outcome.Err == nil && outcome.Stored == len(messages))
		}
	}()
	go func() {
		select {
		case <-ctx.Done():
		case <-life:
			cancel(ErrUnavailable)
		case <-sent.refused():
			cancel(&BatchStopError{Cause: sent.result()})
		}
	}()
	check := func() error {
		if w.answers.isStopped() {
			return ErrWindowStopped
		}
		if !w.current() {
			return fmt.Errorf("bus: %w: the window's connection was lost or reconnected during its fast batch", ErrUnavailable)
		}
		if err := w.expired(); err != nil {
			return err
		}
		return context.Cause(ctx)
	}
	wait := publishAcknowledgementTimeout
	gate, err := w.batchGate(ctx, wait)
	outcome.Gate = gate
	if err != nil {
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
	var reportedGate uint64
	publisher, err := w.newFastPublisher(js,
		jetstreamext.FastPublishFlowControl{AckTimeout: wait + time.Second, MaxOutstandingAcks: uint16(len(messages))},
		jetstreamext.WithFastPublisherErrorHandler(func(err error) {
			reportedMu.Lock()
			defer reportedMu.Unlock()
			if reported == nil {
				reported = err
				if errors.Is(err, jetstreamext.ErrFastBatchNotEnabled) {
					reportedGate = w.client.batchGateReads.Add(1)
				}
			}
		}))
	if err != nil {
		outcome.Err = &BatchStopError{Cause: err}
		return outcome
	}
	finish := func() {
		closing = true
		go func() {
			w.finishClose(publisher, life, wait)
			sent.end(false)
		}()
	}
	defer func() {
		if outcome.Err == nil || outcome.Sent == 0 || publisher.IsClosed() {
			return
		}
		if w.answers.isStopped() {
			finish()
			return
		}
		if ack := w.closeBatch(publisher, life, wait); ack != nil {
			outcome.Stored = max(outcome.Stored, min(len(messages), int(ack.BatchSize)))
			cover()
		}
		if !publisher.IsClosed() {
			finish()
		}
	}()
	if err := w.fenced(); err != nil {
		outcome.Err = err
		return outcome
	}
	wrote = true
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
				cover()
				if i == 0 {
					w.client.observeAcknowledgedSend(time.Since(began))
				}
			}
		} else {
			commitCtx, commitCancel := w.batchAckContext(ctx)
			var ack *jetstreamext.BatchAck
			ack, err = publisher.CommitMsg(commitCtx, msg)
			if err == nil && ack != nil && ack.BatchSize == uint64(len(messages)) {
				outcome.Gate = w.client.batchGateReads.Add(1)
			}
			commitCancel()
			if ack != nil {
				outcome.Stored = max(outcome.Stored, min(len(messages), int(ack.BatchSize)))
				cover()
				w.client.observeAcknowledgedSend(time.Since(began))
				if ack.BatchSize != uint64(len(messages)) {
					err = fmt.Errorf("commit covered %d of %d messages", ack.BatchSize, len(messages))
				}
			}
		}
		if err != nil {
			if (i == 0 && !publisher.IsClosed()) || orbitUnsent(err) {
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
	cause, refusedAt := reported, reportedGate
	reportedMu.Unlock()
	notEnabled := !errors.Is(err, nats.ErrMaxPayload) &&
		(errors.Is(err, jetstreamext.ErrFastBatchNotEnabled) || errors.Is(cause, jetstreamext.ErrFastBatchNotEnabled))
	if notEnabled {
		outcome.Gate = refusedAt
		if outcome.Gate == 0 {
			outcome.Gate = w.client.batchGateReads.Add(1)
		}
	}
	if cause != nil {
		w.client.log().Warn("bus: the stream reported a fast batch error", "sent", outcome.Sent, "stored", outcome.Stored, "error", cause)
	}
	if errors.Is(err, nats.ErrMaxPayload) {
		cause = w.publishRefusal(err, messages[min(outcome.Sent, len(messages)-1)])
	} else if refusal := w.publishRefusal(err, messages[0]); errors.Is(refusal, ErrUnavailable) {
		outcome.Err = refusal
		return outcome
	}
	if notEnabled {
		cause = ErrStreamTakesNoBatch
	}
	if cause == nil {
		cause = err
	}
	if errors.Is(err, jetstreamext.ErrFastBatchUnknownID) || errors.Is(err, nats.ErrNoResponders) || errors.Is(err, context.DeadlineExceeded) || orbitAnswerTimedOut(err) {
		outcome.Err = fmt.Errorf("bus: %w: %v", ErrNotAcknowledged, err)
	} else {
		outcome.Err = &BatchStopError{Cause: cause}
	}
	return outcome
}

// closeBatch closes the batch only within life, its wait for the answer included: orbit.go v0.4.0
// pings as it waits, and the close and each ping are empty messages on the batch's first subject,
// which a server before 2.14, reached by a reconnect, would store as messages of their own.
func (w *window) closeBatch(publisher fastPublisher, life <-chan struct{}, wait time.Duration) *jetstreamext.BatchAck {
	if CurrentLife(w.conn) != life {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	go func() {
		select {
		case <-life:
			cancel()
		case <-ctx.Done():
		}
	}()
	ack, _ := publisher.Close(ctx)
	return ack
}

// finishClose ends an open batch, trying again every reconnectRecheck and at each
// change of the connection's life, so its acknowledgement subscription never outlasts it: with
// closeBatch while original, the batch's own life, goes on, since nats.go can refuse one write on a
// connection that lives, and with endBatchLocally on any later one.
func (w *window) finishClose(publisher fastPublisher, original <-chan struct{}, wait time.Duration) {
	for !publisher.IsClosed() {
		_ = waitWhileConnecting(context.Background(), w.conn)
		life := CurrentLife(w.conn)
		if w.conn.IsClosed() {
			return
		}
		if life == original {
			w.closeBatch(publisher, original, wait)
		} else {
			endBatchLocally(publisher)
		}
		if publisher.IsClosed() {
			return
		}
		recheck := w.client.ownClock().NewTimer(reconnectRecheck)
		select {
		case <-life:
		case <-recheck.C():
		}
		recheck.Stop()
	}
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

func (w *window) batchGate(ctx context.Context, wait time.Duration) (uint64, error) {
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
				return 0, got.err
			}
			return 0, ErrNoServerVersion
		}
		c.batchVersionLife, c.batchVersion, c.batchVersionRead = w.lifeEnded(), got.version, c.batchGateReads.Add(1)
	}
	version, versionRead := c.batchVersion, c.batchVersionRead
	c.batchVersionMu.Unlock()
	major, minor, patch, prerelease, ok := natsversion.Parse(version)
	if !ok || major < 2 || (major == 2 && (minor < 14 || (minor == 14 && patch == 0 && prerelease))) {
		return versionRead, ErrServerTakesNoBatch
	}
	w.batchGateMu.Lock()
	defer w.batchGateMu.Unlock()
	if !w.batchGateSet {
		readCtx, cancel := context.WithTimeout(ctx, wait)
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
