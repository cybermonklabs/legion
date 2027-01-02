package bus

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const maxAutomaticDeliveryBatch = 200

// automaticDeliveryWrites bounds the writes of one automatic batch that are in flight at once.
const automaticDeliveryWrites = 32

// AutomaticDeliveryBatchItem describes one ordinary-only Dispatch copy and its publication ID. The
// copy is stored on Subject, or on its envelope's Topic where Subject is empty.
type AutomaticDeliveryBatchItem struct {
	SessionID string
	Subject   string
	Envelope  contracts.Envelope
	MessageID string
}

// automaticDeliveryRecipient is the recipient of one effect, with the permit that is that effect's alone.
type automaticDeliveryRecipient struct {
	session    string
	permit     DeliveryPermit
	epoch      uint64
	admission  error
	result     DeliveryPermitResult
	resolveErr error
}

type automaticDeliveryEffect struct {
	message   *nats.Msg
	recipient *automaticDeliveryRecipient
	marker    string
	run       bool
	handed    bool
	seal      uint64
	sequence  uint64
	committed bool
	sendErr   error
	slot      *answerSlot
	covered   bool
	err       error
}

// PublishAutomaticBatchUntil reserves the eligible recipients and stores their routine and Search
// copies in input order for each recipient. Answers report each copy's result. Outcome.Stored counts
// the accepted prefix, and Outcome.Sent counts effect messages handed to NATS.
func (c *Client) PublishAutomaticBatchUntil(ctx context.Context, items []AutomaticDeliveryBatchItem, deadline func() time.Time) BatchSends {
	return c.WindowUntil(deadline).PublishAutomaticBatch(ctx, items)
}

// PublishAutomaticBatch reserves and stores effects on this window's pinned connection. The window's
// deadline ends the wait for the reservation, as it ends a fast batch's first wait, and its stop
// decides each answer not given before it, as BatchSends says: ErrWindowStopped for an effect handed
// to NATS, wrapped in ErrUnsent for one never handed off. A recovery still running at the stop goes
// on alone.
func (w *window) PublishAutomaticBatch(ctx context.Context, items []AutomaticDeliveryBatchItem) BatchSends {
	slots := w.answers.batchSlots(len(items))
	effects := make([]automaticDeliveryEffect, len(items))
	sends := BatchSends{Answers: make([]<-chan error, len(items))}
	for i, slot := range slots {
		effects[i].slot = slot
		sends.Answers[i] = slot.answer
	}
	outcomes := make(chan BatchOutcome, 1)
	sends.Outcome = outcomes
	batchCtx, end, started := w.answers.batch(ctx)
	if !started {
		outcomes <- w.answerAutomaticBatch(effects, false, ErrWindowStopped)
		return sends
	}
	items = slices.Clone(items)
	go func() {
		defer end()
		abandoned, err := w.storeAutomaticBatch(batchCtx, ctx, items, effects)
		outcomes <- w.answerAutomaticBatch(effects, abandoned, err)
	}()
	return sends
}

func (w *window) answerAutomaticBatch(effects []automaticDeliveryEffect, abandoned bool, err error) BatchOutcome {
	outcome := BatchOutcome{}
	for i := range effects {
		effect := &effects[i]
		if effect.handed {
			outcome.Sent++
		}
		answer := ErrWindowStopped
		if !abandoned || !effect.run || effect.covered {
			answer = effect.err
			if answer == nil && err != nil && !effect.run {
				answer = stoppedAutomaticBatch(err)
			}
		}
		w.answers.giveAutomatic(effect.slot, answer, effect.handed)
		if outcome.Err == nil {
			outcome.Err = answer
			if answer == nil {
				outcome.Stored++
			}
		}
	}
	return outcome
}

func (b *answerBook) giveAutomatic(s *answerSlot, err error, handed bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.stopped {
		err = ErrWindowStopped
		if !handed {
			err = unsentBy(err)
		}
	}
	b.giveLocked(s, time.Time{}, err)
}

func (w *window) settleUnlessStopped(settle func()) bool {
	settled := make(chan struct{})
	go func() {
		defer close(settled)
		settle()
	}()
	select {
	case <-settled:
		return true
	case <-w.answers.halting().Done():
	}
	select {
	case <-settled:
		return true
	default:
		return false
	}
}

func (w *window) untilDeadline(parent context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(parent)
	if w.deadline == nil {
		return ctx, func() { cancel(nil) }
	}
	timer := w.client.windowClock.NewTimerAt(w.deadline())
	go func() {
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C():
			}
			if err := w.expired(); err != nil {
				cancel(err)
				return
			}
			timer.ResetAt(w.deadline())
		}
	}()
	return ctx, func() { cancel(nil) }
}

func endedBy(bounded, parent context.Context, err error) error {
	if err == nil || bounded.Err() == nil || parent.Err() != nil {
		return err
	}
	return fmt.Errorf("%w: %w", context.Cause(bounded), err)
}

// storeAutomaticBatch gives each effect a permit of its own and writes it in single writes
// (runAutomaticEffects). A run broken off anywhere leaves each permit's effect stored exactly where
// the permit ends committed.
func (w *window) storeAutomaticBatch(batchCtx, parent context.Context, items []AutomaticDeliveryBatchItem, effects []automaticDeliveryEffect) (bool, error) {
	if len(items) == 0 {
		return false, nil
	}
	if len(items) > maxAutomaticDeliveryBatch {
		return false, fmt.Errorf("an automatic delivery batch holds at most %d effects", maxAutomaticDeliveryBatch)
	}
	check := func() error {
		if err := w.closed(); err != nil {
			return err
		}
		if w.sharedInbox {
			return &BatchStopError{Cause: ErrSharedInboxTakesNoBatch}
		}
		if err := w.expired(); err != nil {
			return err
		}
		return w.pinLost()
	}
	if err := check(); err != nil {
		return false, err
	}
	if err := w.pinToSend(); err != nil {
		return false, err
	}
	var ordered []*automaticDeliveryRecipient
	invalid := make(map[string]error)
	for i, item := range items {
		effect := &effects[i]
		if err := invalid[item.SessionID]; err != nil {
			effect.err = stoppedAutomaticBatch(err)
			continue
		}
		message, err := w.client.automaticBatchMessage(item)
		if err != nil {
			invalid[item.SessionID] = err
			effect.err = unsentBy(err)
			continue
		}
		recipient := &automaticDeliveryRecipient{session: item.SessionID, permit: DeliveryPermit{ID: uuid.NewString()}}
		ordered = append(ordered, recipient)
		effect.message, effect.recipient = message, recipient
	}
	if len(ordered) == 0 {
		return false, nil
	}
	c := w.client
	ctx, cancel := clock.WithShownTimeout(c.publishAcknowledgementClock, batchCtx, PublishBound)
	defer cancel()
	watch, err := c.watchForSend(ctx)
	if err != nil {
		return false, err
	}
	if watch.life != w.lifeEnded() {
		return false, ErrUnavailable
	}
	watch.beforePublish = func() error {
		if watch.lostRequest() {
			return ErrUnavailable
		}
		return check()
	}
	ctx, stopWatching := watch.bound(ctx)
	defer stopWatching()
	limit, _ := c.payloadLimitOf(watch.conn)
	first, endFirst := w.untilDeadline(ctx)
	if err := c.prepareAutomaticBatch(first, watch, ordered); err != nil {
		err = endedBy(first, ctx, err)
		endFirst()
		return false, err
	}
	mayHaveBound, err := c.reserveAutomaticBatch(first, watch, ordered)
	err = endedBy(first, ctx, err)
	endFirst()
	if err != nil {
		if !w.settleUnlessStopped(func() { c.settleUnansweredAutomaticReserve(parent, ordered, mayHaveBound) }) {
			return false, ErrWindowStopped
		}
		for i := range effects {
			if recipient := effects[i].recipient; recipient != nil {
				effects[i].err = unsentBy(errors.Join(ErrAutomaticDeliveryNotStarted, err, recipient.resolveErr))
			}
		}
		return false, nil
	}

	var runs []*automaticDeliveryEffect
	var tooLarge error
	for i := range effects {
		effect := &effects[i]
		recipient := effect.recipient
		if recipient == nil {
			continue
		}
		if recipient.admission != nil {
			effect.err = recipient.admission
			w.answers.giveAutomatic(effect.slot, effect.err, false)
			continue
		}
		effect.message.Header.Set(ControllerDeliveryEpochHeader, strconv.FormatUint(recipient.epoch, 10))
		effect.marker = automaticDeliveryDuplicate(recipient.session, *effect.message)
		effect.message.Header.Set(nats.ExpectedStreamHdr, Stream)
		// The effect is measured with the widest seal sequence that its condition can name.
		underSeal(effect.message.Header, ControllerDeliveryPermits+recipient.permit.ID, math.MaxUint64)
		if tooLarge == nil {
			tooLarge = c.lineFits(effect.message, inboxReply)
		}
		if tooLarge == nil {
			tooLarge = windowSendTooLarge(effect.message, items[i].Envelope.KeptAt != nil, limit)
		}
		effect.run = true
		runs = append(runs, effect)
	}
	if tooLarge != nil {
		for _, effect := range runs {
			effect.sendErr = tooLarge
		}
	} else {
		c.runAutomaticEffects(ctx, watch, runs)
	}
	var stored []*answerSlot
	for _, effect := range runs {
		if effect.committed {
			effect.covered = true
			stored = append(stored, effect.slot)
		}
	}
	w.answers.cover(stored, c.windowClock.Now())
	if !w.settleUnlessStopped(func() { c.settleAutomaticBatch(parent, runs) }) {
		return true, ErrWindowStopped
	}
	return false, nil
}

func (c *Client) automaticBatchMessage(item AutomaticDeliveryBatchItem) (*nats.Msg, error) {
	envelope := item.Envelope
	subject := cmp.Or(item.Subject, envelope.Topic)
	if !RequiresControllerDeliveryClass(subject, envelope) || (envelope.ControllerDelivery != ControllerDeliveryRoutine && envelope.ControllerDelivery != ControllerDeliverySearch) {
		return nil, ControllerDeliveryClassError(subject, envelope)
	}
	if err := checkSubject(subject); err != nil {
		return nil, err
	}
	if !StreamCaptures(subject) || !automaticBatchRecipientMatches(subject, item.SessionID) {
		return nil, fmt.Errorf("invalid automatic delivery subject %q for recipient %q", subject, item.SessionID)
	}
	id := item.MessageID
	if id == "" {
		id = StoredMsgID(envelope)
	}
	if id == "" {
		return nil, ErrNoForwardMsgID
	}
	data, err := marshalDeliveryEnvelope(subject, envelope)
	if err != nil {
		return nil, err
	}
	header, err := c.envelopeHeader(subject, envelope, id, nil, nil)
	if err != nil {
		return nil, err
	}
	return &nats.Msg{Subject: subject, Data: data, Header: header}, nil
}

func automaticBatchRecipientMatches(subject, session string) bool {
	if !native.ValidSubjectToken(session) {
		return false
	}
	if form, ok := contracts.PerSessionFormOf(subject); ok {
		return form.Kind == contracts.PerSessionFormDispatch && form.Session == session
	}
	if twin, ok := contracts.LegacyTwin(subject); ok && strings.HasPrefix(subject, contracts.AgentTopicPrefix) {
		subject = twin
	}
	if subject == contracts.LegacyAgentSubject(session) {
		return true
	}
	for _, prefix := range []string{native.SessionMailboxPrefix, native.SessionLivePrefix} {
		if contextID, ok := strings.CutPrefix(subject, prefix+session+"."); ok {
			return native.ValidNativeSessionID(session) && native.ValidContextID(contextID)
		}
	}
	return false
}

// eachAtOnce calls write for each index below n, up to automaticDeliveryWrites at once, and
// returns when all have returned.
func eachAtOnce(n int, write func(int)) {
	var writing sync.WaitGroup
	slots := make(chan struct{}, automaticDeliveryWrites)
	for i := range n {
		slots <- struct{}{}
		writing.Go(func() {
			defer func() { <-slots }()
			write(i)
		})
	}
	writing.Wait()
}

// prepareAutomaticBatch stores each recipient's pending permit, one single write each. A permit
// stored while another's write fails is bound to nothing, so it authorizes nothing.
func (c *Client) prepareAutomaticBatch(ctx context.Context, watch connWatch, recipients []*automaticDeliveryRecipient) error {
	failed := make([]error, len(recipients))
	eachAtOnce(len(recipients), func(i int) {
		recipient := recipients[i]
		ack, err := c.writeDeliveryPart(ctx, watch, deliveryPermitRecord(recipient.permit, DeliveryPermitPending, 0))
		if err != nil {
			failed[i] = err
			return
		}
		recipient.permit.Sequence = ack.Sequence
	})
	for _, err := range failed {
		if err != nil {
			return err
		}
	}
	return nil
}

func (c *Client) reserveAutomaticBatch(ctx context.Context, watch connWatch, recipients []*automaticDeliveryRecipient) (bool, error) {
	request := ControllerDeliveryBatchReserveRequest{Reservations: make([]ControllerDeliveryBatchReservation, len(recipients))}
	for i, recipient := range recipients {
		request.Reservations[i] = ControllerDeliveryBatchReservation{SessionID: recipient.session, Permit: recipient.permit}
	}
	data, err := json.Marshal(request)
	if err != nil {
		return false, err
	}
	const operation = ControllerDeliveryBatchReserveOperation
	attempted := false
	watch.onPublish = func(error) { attempted = true }
	answer, err := c.requestControllerDeliveryOn(ctx, watch, ControllerDeliveryServicePrefix+operation, ControllerDeliveryReplyPrefix, data, controllerDeliveryResend(operation))
	mayHaveBound := attempted && !errors.Is(err, nats.ErrNoResponders)
	admissions, err := decodeControllerDeliveryAnswer[[]ControllerDeliveryBatchAdmission](operation, answer, err)
	if err != nil {
		return mayHaveBound, err
	}
	if len(admissions) != len(recipients) {
		return mayHaveBound, fmt.Errorf("controller delivery reserved %d positions, want %d", len(admissions), len(recipients))
	}
	for _, admission := range admissions {
		if admission.Controller && admission.Pending || (admission.Epoch == 0) != (admission.Controller || admission.Pending) {
			return mayHaveBound, errors.New("controller delivery returned an invalid batch admission")
		}
	}
	for i, admission := range admissions {
		recipient := recipients[i]
		switch {
		case admission.Controller:
			recipient.admission = ErrAutomaticDeliveryIneligible
		case admission.Pending:
			recipient.admission = fmt.Errorf("%w: %w: the recipient's delivery epoch is not ready", ErrAutomaticDeliveryNotStarted, ErrDeliveryPermitLost)
		default:
			recipient.epoch = admission.Epoch
		}
	}
	return mayHaveBound, nil
}

// runAutomaticEffects writes each effect's permit as commitDeliveryPermitAt does, in three steps: the
// marker and the seal of every effect; then each recipient session's effects in input order, one at
// a time, each held to its seal; then the committed records. Writes of different permits go out
// together, up to automaticDeliveryWrites at once. A session's effect whose write fails, other than
// one that the stream already holds from another write, stops that session's later effects, so no
// later effect is stored before an earlier one.
func (c *Client) runAutomaticEffects(ctx context.Context, watch connWatch, runs []*automaticDeliveryEffect) {
	eachAtOnce(len(runs), func(i int) {
		effect := runs[i]
		permit := effect.recipient.permit
		if err := c.markDelivery(ctx, watch, effect.marker, permit); err != nil {
			effect.sendErr = err
			return
		}
		sealed, err := c.writeDeliveryPart(ctx, watch, deliveryPermitSeal(permit, effect.message.Subject, 0))
		if err != nil {
			effect.sendErr = err
			return
		}
		effect.seal = sealed.Sequence
	})
	var sessions [][]*automaticDeliveryEffect
	chain := make(map[string]int)
	for _, effect := range runs {
		at, seen := chain[effect.recipient.session]
		if !seen {
			at = len(sessions)
			chain[effect.recipient.session] = at
			sessions = append(sessions, nil)
		}
		sessions[at] = append(sessions[at], effect)
	}
	eachAtOnce(len(sessions), func(i int) {
		var stopped error
		for _, effect := range sessions[i] {
			if stopped != nil {
				effect.sendErr = errors.Join(effect.sendErr, stopped)
				continue
			}
			if effect.seal == 0 {
				if !errors.Is(effect.sendErr, ErrDeliveryPermitLost) {
					stopped = effect.sendErr
				}
				continue
			}
			subject := ControllerDeliveryPermits + effect.recipient.permit.ID
			underSeal(effect.message.Header, subject, effect.seal)
			sending := watch
			sending.onPublish = func(err error) {
				if err == nil {
					effect.handed = true
				}
			}
			began := time.Now()
			stored, err := c.writeDeliveryPart(ctx, sending, effect.message)
			if err == nil && stored.Duplicate {
				held, readErr := c.storedMessage(ctx, struct {
					Sequence uint64 `json:"seq"`
				}{Sequence: stored.Sequence}, leaderReadTry)
				switch {
				case readErr != nil:
					err = fmt.Errorf("%w: read the stored copy of the effect's message ID: %w", ErrUnacknowledged, readErr)
				case !storedUnderSeal(held, subject, effect.seal):
					effect.sendErr = errStoredByAnotherWrite
					continue
				}
			}
			if err != nil {
				effect.sendErr, stopped = err, err
				continue
			}
			effect.sequence = stored.Sequence
			c.observeAcknowledgedSend(AcknowledgedSend{Subject: effect.message.Subject, RoundTrip: time.Since(began)})
		}
	})
	eachAtOnce(len(runs), func(i int) {
		effect := runs[i]
		if effect.sequence == 0 {
			return
		}
		if _, err := c.writeDeliveryPart(ctx, watch, deliveryPermitCommit(effect.recipient.permit, effect.seal, effect.sequence)); err != nil {
			effect.sendErr = fmt.Errorf("%w: record the committed delivery permit: %w", ErrUnacknowledged, err)
			return
		}
		effect.committed = true
	})
}

func (c *Client) settleUnansweredAutomaticReserve(parent context.Context, recipients []*automaticDeliveryRecipient, mayHaveBound bool) {
	record, cancel := context.WithTimeout(context.WithoutCancel(parent), 2*PublishBound)
	defer cancel()
	var resolving sync.WaitGroup
	for _, recipient := range recipients {
		resolving.Go(func() {
			result, err := c.ResolveDeliveryPermit(record, recipient.permit)
			switch {
			case err != nil:
				recipient.resolveErr = fmt.Errorf("resolve the permit after an unanswered batch reservation: %w", err)
			case result != DeliveryPermitCommitted && result != DeliveryPermitCanceled:
				recipient.resolveErr = fmt.Errorf("resolve the permit after an unanswered batch reservation: nonterminal result %q", result)
			case mayHaveBound:
				if err := c.FinishControllerDelivery(record, recipient.permit, result); err != nil {
					recipient.resolveErr = fmt.Errorf("finish the permit after an unanswered batch reservation: %w", err)
				}
			}
		})
	}
	resolving.Wait()
}

// settleAutomaticBatch resolves each permit whose committed record the run did not store, answers
// its effect from the permit's verdict, and records every verdict with Dispatch.
func (c *Client) settleAutomaticBatch(parent context.Context, runs []*automaticDeliveryEffect) {
	recovery := context.WithoutCancel(parent)
	resolve, stopResolving := context.WithTimeout(recovery, 2*PublishBound)
	eachAtOnce(len(runs), func(i int) {
		effect := runs[i]
		if effect.committed {
			effect.recipient.result = DeliveryPermitCommitted
			return
		}
		effect.err = c.resolveAutomaticBatchEffect(resolve, effect)
	})
	stopResolving()
	var results ControllerDeliveryBatchFinishRequest
	for _, effect := range runs {
		if recipient := effect.recipient; recipient.epoch != 0 && recipient.resolveErr == nil && recipient.result != "" {
			results.Results = append(results.Results, ControllerDeliveryFinishRequest{Permit: recipient.permit, Result: recipient.result})
		}
	}
	if len(results.Results) == 0 {
		return
	}
	record, cancel := context.WithTimeout(recovery, 2*PublishBound)
	defer cancel()
	if _, err := ControllerDeliveryRequest[struct{}](record, c, ControllerDeliveryBatchFinishOperation, results); err != nil {
		c.log().Warn("controller delivery batch awaits settlement", "permits", len(results.Results), "error", err)
	}
}

func (c *Client) resolveAutomaticBatchEffect(ctx context.Context, effect *automaticDeliveryEffect) error {
	recipient := effect.recipient
	result, verdict, err := c.resolveDeliveryPermit(ctx, recipient.permit)
	if err != nil {
		recipient.resolveErr = err
		return fmt.Errorf("%w: %v; resolve delivery permit: %v", ErrUnacknowledged, effect.sendErr, err)
	}
	recipient.result = result
	switch result {
	case DeliveryPermitCommitted:
		sequence, err := committedEffectSequence(verdict)
		if err != nil {
			return err
		}
		_, err = c.readDeliveryEffect(ctx, sequence, *effect.message, false)
		return err
	case DeliveryPermitCanceled:
		if effect.marker != "" {
			sequence, marked, err := c.markedEffect(ctx, effect.marker, recipient.permit)
			if err == nil && marked {
				_, err = c.readDeliveryEffect(ctx, sequence, *effect.message, true)
				return err
			}
			if err != nil && !errors.Is(err, nats.ErrMsgNotFound) {
				return fmt.Errorf("%w: read delivery duplicate marker: %w", ErrUnacknowledged, err)
			}
		}
		return stoppedAutomaticBatch(cmp.Or(effect.sendErr, ErrDeliveryPermitLost))
	default:
		return fmt.Errorf("%w: no terminal broker result for the delivery permit", ErrUnacknowledged)
	}
}

func stoppedAutomaticBatch(err error) error {
	if errors.Is(err, ErrWindowDeadline) || errors.Is(err, ErrWindowStopped) ||
		errors.Is(err, ErrUnavailable) || errors.Is(err, ErrAutomaticDeliveryNotStarted) {
		return unsentBy(err)
	}
	return unsentBy(&BatchStopError{Cause: err})
}
