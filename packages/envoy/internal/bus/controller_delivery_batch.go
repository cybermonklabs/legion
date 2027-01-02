package bus

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

// AutomaticDeliveryBatchItem describes one ordinary-only Dispatch copy and its publication ID. The
// copy is stored on Subject, or on its envelope's Topic where Subject is empty.
type AutomaticDeliveryBatchItem struct {
	SessionID string
	Subject   string
	Envelope  contracts.Envelope
	MessageID string
}

type automaticDeliveryRecipient struct {
	session     string
	permit      DeliveryPermit
	epoch       uint64
	admission   error
	witnessPart int
	result      DeliveryPermitResult
	resolveErr  error
	witnessErr  error
	witnessSeq  uint64
}

type automaticDeliveryEffect struct {
	message   *nats.Msg
	recipient *automaticDeliveryRecipient
	marker    string
	part      int
	slot      *answerSlot
	covered   bool
	err       error
}

type deliveryPartsResult struct {
	sequence        uint64
	handed          int
	commitAttempted bool
}

// PublishAutomaticBatchUntil reserves the eligible recipients and stores their routine and Search
// copies in input order. Answers report each copy's result. Outcome.Stored counts the accepted
// prefix, and Outcome.Sent counts effect messages handed to NATS, including staged parts.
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
		outcomes <- w.answerAutomaticBatch(effects, 0, false, ErrWindowStopped)
		return sends
	}
	items = slices.Clone(items)
	go func() {
		defer end()
		parts, abandoned, err := w.storeAutomaticBatch(batchCtx, ctx, items, effects)
		outcomes <- w.answerAutomaticBatch(effects, parts, abandoned, err)
	}()
	return sends
}

func (w *window) answerAutomaticBatch(effects []automaticDeliveryEffect, parts int, abandoned bool, err error) BatchOutcome {
	outcome := BatchOutcome{}
	for i := range effects {
		effect := &effects[i]
		handed := effect.part != 0 && effect.part <= parts
		if handed {
			outcome.Sent++
		}
		answer := ErrWindowStopped
		if !abandoned || effect.part == 0 || effect.covered {
			answer = effect.err
			if answer == nil && err != nil && effect.part == 0 {
				answer = stoppedAutomaticBatch(err)
			}
		}
		w.answers.giveAutomatic(effect.slot, answer, handed)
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

func (w *window) storeAutomaticBatch(batchCtx, parent context.Context, items []AutomaticDeliveryBatchItem, effects []automaticDeliveryEffect) (int, bool, error) {
	if len(items) == 0 {
		return 0, false, nil
	}
	if len(items) > maxAutomaticDeliveryBatch {
		return 0, false, fmt.Errorf("an automatic delivery batch holds at most %d effects", maxAutomaticDeliveryBatch)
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
		return 0, false, err
	}
	if err := w.pinToSend(); err != nil {
		return 0, false, err
	}
	recipients := make(map[string]*automaticDeliveryRecipient)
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
		recipient := recipients[item.SessionID]
		if recipient == nil {
			recipient = &automaticDeliveryRecipient{session: item.SessionID, permit: DeliveryPermit{ID: uuid.NewString()}}
			recipients[item.SessionID] = recipient
			ordered = append(ordered, recipient)
		}
		effect.message, effect.recipient = message, recipient
	}
	if len(ordered) == 0 {
		return 0, false, nil
	}
	c := w.client
	ctx, cancel := clock.WithShownTimeout(c.publishAcknowledgementClock, batchCtx, PublishBound)
	defer cancel()
	watch, err := c.watchForSend(ctx)
	if err != nil {
		return 0, false, err
	}
	if watch.life != w.lifeEnded() {
		return 0, false, ErrUnavailable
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
	if err := c.prepareAutomaticBatch(first, watch, ordered, limit); err != nil {
		err = endedBy(first, ctx, err)
		endFirst()
		return 0, false, err
	}
	mayHaveBound, err := c.reserveAutomaticBatch(first, watch, ordered)
	err = endedBy(first, ctx, err)
	endFirst()
	if err != nil {
		if !w.settleUnlessStopped(func() { c.settleUnansweredAutomaticReserve(parent, ordered, mayHaveBound) }) {
			return 0, false, ErrWindowStopped
		}
		for i := range effects {
			if recipient := effects[i].recipient; recipient != nil {
				effects[i].err = unsentBy(errors.Join(ErrAutomaticDeliveryNotStarted, err, recipient.resolveErr))
			}
		}
		return 0, false, nil
	}

	messages := make([]*nats.Msg, 0, len(ordered)+2*len(effects))
	for _, recipient := range ordered {
		if recipient.epoch == 0 {
			continue
		}
		recipient.witnessPart = len(messages) + 1
		messages = append(messages, deliveryPermitMessage(recipient.permit, DeliveryPermitCommitted))
	}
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
		marker := &nats.Msg{Subject: effect.marker, Data: []byte(recipient.permit.ID), Header: expectLastSubjectSequence(0)}
		messages = append(messages, marker, effect.message)
		effect.part = len(messages)
	}
	laterCopies := make([]bool, len(messages))
	for i := range effects {
		if part := effects[i].part; part != 0 {
			laterCopies[part-1] = items[i].Envelope.KeptAt != nil
		}
	}
	var published deliveryPartsResult
	if len(messages) != 0 {
		published, err = c.publishDeliveryParts(ctx, watch, messages, laterCopies, limit)
	}
	if err == nil {
		var stored []*answerSlot
		for i := range effects {
			if effects[i].part != 0 {
				effects[i].covered = true
				stored = append(stored, effects[i].slot)
			}
		}
		w.answers.cover(stored, c.windowClock.Now())
	}
	commitAttempted, sendErr := published.commitAttempted, err
	if !w.settleUnlessStopped(func() { c.settleAutomaticBatch(parent, ordered, effects, messages, commitAttempted, sendErr) }) {
		return published.handed, true, ErrWindowStopped
	}
	return published.handed, false, nil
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

func deliveryPermitMessage(permit DeliveryPermit, result DeliveryPermitResult) *nats.Msg {
	return &nats.Msg{
		Subject: ControllerDeliveryPermits + permit.ID,
		Data:    []byte(result),
		Header:  expectLastSubjectSequence(permit.Sequence),
	}
}

func (c *Client) prepareAutomaticBatch(ctx context.Context, watch connWatch, recipients []*automaticDeliveryRecipient, limit int64) error {
	parts := make([]*nats.Msg, len(recipients))
	for i, recipient := range recipients {
		parts[i] = deliveryPermitMessage(recipient.permit, DeliveryPermitPending)
	}
	published, err := c.publishDeliveryParts(ctx, watch, parts, nil, limit)
	if err != nil {
		return err
	}
	first := published.sequence - uint64(len(parts)) + 1
	for i, recipient := range recipients {
		recipient.permit.Sequence = first + uint64(i)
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

func (c *Client) publishDeliveryParts(ctx context.Context, watch connWatch, messages []*nats.Msg, laterCopies []bool, limit int64) (deliveryPartsResult, error) {
	var published deliveryPartsResult
	id := uuid.NewString()
	count := len(messages)
	for i, message := range messages {
		message.Header.Set(nats.ExpectedStreamHdr, Stream)
		message.Header.Set(batchID, id)
		message.Header.Set(batchSequence, strconv.Itoa(i+1))
		reply := noReply
		if i == 0 || i == count-1 {
			reply = inboxReply
		}
		if i == count-1 {
			message.Header.Set(batchCommit, "1")
		}
		if err := c.lineFits(message, reply); err != nil {
			return published, err
		}
		if err := windowSendTooLarge(message, i < len(laterCopies) && laterCopies[i], limit); err != nil {
			return published, err
		}
	}
	for i, message := range messages {
		watch.onPublish = func(err error) {
			published.commitAttempted = i == count-1
			if err == nil {
				published.handed = i + 1
			}
		}
		if i != 0 && i != count-1 {
			if err := publishWatchedMessage(ctx, watch, message); err != nil {
				return published, c.refused(err, message)
			}
			continue
		}
		began := time.Now()
		reply, err := c.requestConfirmedOn(ctx, watch, message, false, 0)
		if err != nil {
			return published, err
		}
		if i == count-1 {
			ack, err := parseDeliveryPermitAck(reply.Data, id, uint64(count))
			if err == nil && (ack.Sequence < uint64(count) || ack.Duplicate) {
				err = fmt.Errorf("%w: invalid sequence or duplicate acknowledgement for an atomic delivery batch", ErrUnacknowledged)
			}
			if err == nil {
				published.sequence = ack.Sequence
				c.observeAcknowledgedSend(AcknowledgedSend{Subject: message.Subject, RoundTrip: time.Since(began)})
			}
			return published, err
		}
		if len(reply.Data) != 0 {
			return published, checkedDeliveryPermitAck(reply.Data, id, uint64(count))
		}
		c.observeAcknowledgedSend(AcknowledgedSend{Subject: message.Subject, RoundTrip: time.Since(began)})
	}
	return published, ErrBatchStopped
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

func (c *Client) settleAutomaticBatch(parent context.Context, recipients []*automaticDeliveryRecipient, effects []automaticDeliveryEffect, messages []*nats.Msg, commitAttempted bool, sendErr error) {
	recovery := context.WithoutCancel(parent)
	resolve, stopResolving := context.WithTimeout(recovery, 2*PublishBound)
	var results ControllerDeliveryBatchFinishRequest
	var resolving sync.WaitGroup
	for _, recipient := range recipients {
		if sendErr == nil && recipient.epoch != 0 {
			recipient.result = DeliveryPermitCommitted
			continue
		}
		resolving.Go(func() {
			var witness StoredMessage
			recipient.result, witness, recipient.resolveErr = c.resolveDeliveryPermit(resolve, recipient.permit)
			if !commitAttempted || recipient.result != DeliveryPermitCommitted || recipient.epoch == 0 {
				return
			}
			part := messages[recipient.witnessPart-1]
			header, headerErr := nats.DecodeHeadersMsg(witness.HeaderBlock)
			if headerErr != nil {
				recipient.witnessErr = fmt.Errorf("decode the committed delivery witness: %w", headerErr)
				return
			}
			if header.Get(batchID) != part.Header.Get(batchID) ||
				header.Get(batchSequence) != part.Header.Get(batchSequence) ||
				header.Get(nats.ExpectedLastSubjSeqHdr) != part.Header.Get(nats.ExpectedLastSubjSeqHdr) {
				recipient.witnessErr = errors.New("the committed delivery witness does not match the batch")
				return
			}
			recipient.witnessSeq = witness.Sequence
		})
	}
	resolving.Wait()
	stopResolving()
	record, cancel := context.WithTimeout(recovery, 2*PublishBound)
	defer cancel()
	for _, recipient := range recipients {
		if recipient.epoch != 0 && recipient.resolveErr == nil && recipient.result != "" {
			results.Results = append(results.Results, ControllerDeliveryFinishRequest{Permit: recipient.permit, Result: recipient.result})
		}
	}
	if len(results.Results) != 0 {
		resolving.Go(func() {
			if _, err := ControllerDeliveryRequest[struct{}](record, c, ControllerDeliveryBatchFinishOperation, results); err != nil {
				c.log().Warn("controller delivery batch awaits settlement", "permits", len(results.Results), "error", err)
			}
		})
	}
	if sendErr != nil {
		for i := range effects {
			effect := &effects[i]
			if effect.part == 0 {
				continue
			}
			if !commitAttempted {
				effect.err = stoppedAutomaticBatch(sendErr)
				continue
			}
			resolving.Go(func() {
				effect.err = c.resolveAutomaticBatchEffect(record, effect, sendErr)
			})
		}
	}
	resolving.Wait()
}

func (c *Client) resolveAutomaticBatchEffect(ctx context.Context, effect *automaticDeliveryEffect, sendErr error) error {
	recipient := effect.recipient
	if recipient.resolveErr != nil {
		return fmt.Errorf("%w: %v; resolve delivery permit: %v", ErrUnacknowledged, sendErr, recipient.resolveErr)
	}
	switch recipient.result {
	case DeliveryPermitCommitted:
		if recipient.witnessErr != nil {
			return fmt.Errorf("%w: %v; confirm delivery witness: %v", ErrUnacknowledged, sendErr, recipient.witnessErr)
		}
		sequence := recipient.witnessSeq + uint64(effect.part-recipient.witnessPart)
		_, err := c.readDeliveryEffect(ctx, sequence, *effect.message, false)
		return err
	case DeliveryPermitCanceled:
		previous, err := c.LastStoredMessage(ctx, effect.marker)
		if err == nil {
			_, err = c.readDeliveryEffect(ctx, previous.Sequence+1, *effect.message, true)
			return err
		}
		if errors.Is(err, nats.ErrMsgNotFound) {
			return stoppedAutomaticBatch(sendErr)
		}
		return fmt.Errorf("%w: read delivery duplicate marker: %w", ErrUnacknowledged, err)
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
