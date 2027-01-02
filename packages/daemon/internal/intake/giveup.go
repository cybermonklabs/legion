package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/subjectforms"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	defaultNakDelayCap      = 5 * time.Minute
	defaultGiveUpDeliveries = 21
	defaultGiveUpAfter      = time.Hour
	defaultRetentionMargin  = time.Minute
	failureSweepEvery       = time.Minute
	stopGiveUpBound         = 2 * time.Second
)

const (
	giveUpLine             = "intake: a message was given up"
	giveUpErrorInFull      = "intake: a given-up message's error in full; the record and the give-up line keep its start"
	droppedFailedEventLine = "intake: a failed event that names no Legion issue was dropped"
)

func nakDelay(delivered uint64, spec ConsumerSpec) time.Duration {
	if delivered == 0 {
		return spec.NakDelayCap
	}
	delay := spec.NakDelay
	for range delivered - 1 {
		if delay > spec.NakDelayCap-delay {
			return spec.NakDelayCap
		}
		delay *= 2
	}
	return min(delay, spec.NakDelayCap)
}

func retryDelay(delivered uint64, spec ConsumerSpec, err error) (delay time.Duration, waiting bool) {
	var later *RetryLater
	if errors.As(err, &later) && later.Waiting {
		return max(spec.NakDelay, later.After), true
	}
	delay = nakDelay(delivered, spec)
	if later != nil && later.After > delay {
		delay = later.After
	}
	return delay, false
}

const issueReturnDelayCap = 30 * time.Second

const issueReturnWarnEvery = time.Minute

func issueReturnDelay(delivered uint64, spec ConsumerSpec) time.Duration {
	spec.NakDelayCap = min(spec.NakDelayCap, issueReturnDelayCap)
	if spec.NakDelayCap <= 0 {
		spec.NakDelayCap = issueReturnDelayCap
	}
	return nakDelay(max(delivered, 1), spec)
}

type issueWarnings struct {
	mu   sync.Mutex
	last map[string]time.Time
}

func (w *issueWarnings) level(issue string, now time.Time) slog.Level {
	if w == nil {
		return slog.LevelWarn
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if at, seen := w.last[issue]; seen && now.Sub(at) < issueReturnWarnEvery {
		return slog.LevelDebug
	}
	if w.last == nil {
		w.last = make(map[string]time.Time)
	}
	for key, at := range w.last {
		if now.Sub(at) >= issueReturnWarnEvery {
			delete(w.last, key)
		}
	}
	w.last[issue] = now
	return slog.LevelWarn
}

func giveUpDue(delivered uint64, firstFailed, now time.Time, spec ConsumerSpec) bool {
	return delivered >= uint64(spec.GiveUpDeliveries) && now.Sub(firstFailed) >= spec.GiveUpAfter
}

func retentionEnds(stored, next time.Time, margin time.Duration) bool {
	return stored.Add(subjectforms.NotificationRetention - margin).Before(next)
}

func didNotEndError(delivery uint64, recorded string) string {
	sentence := fmt.Sprintf("delivery %d did not end in a recorded failure: the daemon stopped or crashed while it ran, or the record of its failure was not written", delivery)
	if recorded == "" {
		return sentence
	}
	return sentence + "; the last recorded error: " + recorded
}

type remadeFailures struct {
	mu   sync.Mutex
	seqs map[remadeFailure]struct{}
}

type remadeFailure struct {
	consumer string
	seq      uint64
}

func (r *remadeFailures) add(consumer string, failures []record.OpenFailure) {
	if len(failures) == 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.seqs == nil {
		r.seqs = map[remadeFailure]struct{}{}
	}
	for _, failure := range failures {
		r.seqs[remadeFailure{consumer, failure.StreamSeq}] = struct{}{}
	}
}

func (r *remadeFailures) has(consumer string, seq uint64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.seqs[remadeFailure{consumer, seq}]
	return ok
}

func (r *remadeFailures) forget(consumer string, seq uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.seqs, remadeFailure{consumer, seq})
}

func readRemadeFailures(ctx context.Context, pool store.TxPool, project, consumer string, remade *remadeFailures) error {
	var failures []record.OpenFailure
	if err := store.TransactWith(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		failures, err = record.NewStore().ListPassedFailures(ctx, tx, project, consumer, math.MaxUint64)
		return err
	}); err != nil {
		return fmt.Errorf("read the open failures of durable consumer %s: %w", consumer, err)
	}
	remade.add(consumer, failures)
	return nil
}

type consumerRun struct {
	spec     ConsumerSpec
	pool     store.TxPool
	names    *issueNames
	remade   *remadeFailures
	applied  *appliedEvents
	placed   *time.Time
	warned   *issueWarnings
	progress *consumerProgress
}

func (r consumerRun) settle(metadata *jetstream.MsgMetadata) {
	if r.progress != nil {
		r.progress.settle(metadata, r.spec.Clock.Now())
	}
}

func (r consumerRun) intakeMessage(message jetstream.Msg, metadata *jetstream.MsgMetadata, source, eventID string) record.IntakeMessage {
	return record.IntakeMessage{Project: r.spec.Project, Consumer: metadata.Consumer, Subject: message.Subject(),
		StreamSeq: metadata.Sequence.Stream, StoredAt: metadata.Timestamp, Headers: record.IntakeHeaders(message.Headers()),
		Payload: message.Data(), EventSource: source, EventID: eventID}
}

func (r consumerRun) mayHaveFailed(metadata *jetstream.MsgMetadata) bool {
	return metadata.NumDelivered >= 2 || r.remade.has(metadata.Consumer, metadata.Sequence.Stream)
}

func (r consumerRun) position(metadata *jetstream.MsgMetadata, mayHaveFailed bool) *streamPosition {
	return &streamPosition{project: r.spec.Project, consumer: metadata.Consumer, seq: metadata.Sequence.Stream,
		time: metadata.Timestamp, openFailure: mayHaveFailed}
}

func (r consumerRun) acknowledgeUnapplied(ctx context.Context, message jetstream.Msg, metadata *jetstream.MsgMetadata, decoded decodedMessage) bool {
	position := r.position(metadata, r.mayHaveFailed(metadata))
	work, cancel := context.WithTimeout(pg.Worker(ctx, pg.ClassSupervise), r.spec.AckWait)
	defer cancel()
	if err := position.clearFailure(work, r.pool); err != nil {
		outcome := nakOutcome("delete the open failure of a message acknowledged unapplied", "nak a message to acknowledge unapplied", err)
		outcome.settled = true
		return r.failed(ctx, message, metadata, decoded, outcome)
	}
	return acknowledged(message, metadata, r, position)
}

func (r consumerRun) undecodable(ctx context.Context, message jetstream.Msg, metadata *jetstream.MsgMetadata, decodeErr error) bool {
	spec := r.spec
	var attributes []any
	if errors.Is(decodeErr, errIssueNameInNeitherForm) {
		attributes = append(attributes, "neither_form_count", r.names.neither.Add(1))
	}
	terminate, err := r.recordUndecodable(pg.Worker(ctx, pg.ClassSupervise), message, metadata, decodeErr, attributes)
	if terminate {
		return r.terminate(message, metadata)
	}
	nakResolve(spec, message, metadata, "", nakOutcome("record the give-up of a message that does not decode",
		"nak the message that does not decode", errors.Join(err, decodeErr)))
	return false
}

func (r consumerRun) recordUndecodable(ctx context.Context, message jetstream.Msg, metadata *jetstream.MsgMetadata, decodeErr error, attributes []any) (bool, error) {
	now := r.spec.Clock.Now()
	failing := r.intakeMessage(message, metadata, "", "")
	err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		owner, unowned, err := ownerOfFailedEvent(ctx, tx, failing, decodedMessage{})
		if err != nil {
			return err
		}
		if unowned {
			return r.dropFailedEvent(ctx, tx, message, metadata, failing, r.mayHaveFailed(metadata), decodeErr.Error(), attributes...)
		}
		given, recorded, err := record.NewStore().RecordUndecodable(ctx, tx, failing, int(metadata.NumDelivered), decodeErr.Error(), now)
		if err != nil || !recorded {
			return err
		}
		return r.recordGiveUp(ctx, tx, metadata, given, owner, now, decodeErr.Error(), attributes...)
	})
	return err == nil, err
}

// dropFailedEvent drops a failed event that no one owns: no Legion issue, and for an agent's event no
// claim (ownerOfFailedEvent). It deletes the event's open failure, where open says the event can have
// one, and logs the dropped warning: no record is kept and nobody is told.
func (r consumerRun) dropFailedEvent(ctx context.Context, tx pgx.Tx, message jetstream.Msg, metadata *jetstream.MsgMetadata, failing record.IntakeMessage, open bool, why string, attributes ...any) error {
	if open {
		if _, err := record.NewStore().ClearIntakeFailure(ctx, tx, failing.Project, failing.Consumer, failing.StreamSeq, failing.StoredAt); err != nil {
			return err
		}
	}
	pg.OnCommit(ctx, func() {
		r.remade.forget(failing.Consumer, failing.StreamSeq)
		logMessage(r.spec.Logger, slog.LevelWarn, droppedFailedEventLine, message, append([]any{
			"event_id", failing.EventID, "delivered", metadata.NumDelivered, "error", why,
		}, attributes...)...)
	})
	return nil
}

func (r consumerRun) noteRedelivery(ctx context.Context, message jetstream.Msg, metadata *jetstream.MsgMetadata, decoded decodedMessage) (decided, handled bool) {
	spec := r.spec
	delivered := metadata.NumDelivered
	ctx = pg.Worker(ctx, pg.ClassSupervise)
	now := spec.Clock.Now()
	failing := r.intakeMessage(message, metadata, decoded.Source, decoded.EventID)
	var givenUp, givingUp bool
	err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		failure, err := record.NewStore().NoteRedelivery(ctx, tx, failing, int(delivered), now)
		if err != nil {
			return err
		}
		switch {
		case failure.GivenUp():
			givenUp = true
		case uint64(failure.EndedDelivery) < delivered-1 && giveUpDue(delivered-1, failure.FirstFailedAt, now, spec):
			givingUp = true
			owner, unowned, err := ownerOfFailedEvent(ctx, tx, failing, decoded)
			if err != nil {
				return err
			}
			why := didNotEndError(delivered-1, failure.LastError)
			if unowned {
				return r.dropAtGiveUp(ctx, tx, message, metadata, failing, record.GiveUpDidNotEnd, why)
			}
			return r.giveUpOpen(ctx, tx, metadata, failure.ID, owner, record.GiveUpDidNotEnd, why, now)
		}
		return nil
	})
	switch {
	case givenUp:
		return true, r.terminate(message, metadata)
	case givingUp && err != nil:
		nakResolve(spec, message, metadata, decoded.EventID, nakOutcome("give up a message whose delivery did not end",
			"nak the message whose give-up was not recorded", err))
		return true, false
	case givingUp:
		return true, r.terminate(message, metadata)
	case err != nil:
		r.noteFailed(message, decoded, "note a redelivery", err)
	}
	return false, false
}

func (r consumerRun) failed(ctx context.Context, message jetstream.Msg, metadata *jetstream.MsgMetadata, decoded decodedMessage, outcome messageOutcome) bool {
	spec := r.spec
	delivered := metadata.NumDelivered
	now := spec.Clock.Now()
	wait, _ := retryDelay(delivered, spec, outcome.err)
	retention := retentionEnds(metadata.Timestamp, now.Add(wait), spec.RetentionMargin)
	stopping := ctx.Err() != nil
	if stopping {
		if !retention {
			nakResolve(spec, message, metadata, decoded.EventID, outcome)
			return false
		}
		detached, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopGiveUpBound)
		defer cancel()
		ctx = detached
	}
	ctx = pg.Worker(ctx, pg.ClassSupervise)
	terminate, err := r.recordFailure(ctx, message, metadata, decoded, outcome, now, retention, stopping)
	if err != nil {
		r.noteFailed(message, decoded, "record a failed delivery", err)
	}
	if terminate {
		return r.terminate(message, metadata)
	}
	nakResolve(spec, message, metadata, decoded.EventID, outcome)
	return false
}

func (r consumerRun) recordFailure(ctx context.Context, message jetstream.Msg, metadata *jetstream.MsgMetadata, decoded decodedMessage,
	outcome messageOutcome, now time.Time, retention, stopping bool) (bool, error) {
	spec := r.spec
	delivered := metadata.NumDelivered
	lastError := outcome.err.Error()
	failing := r.intakeMessage(message, metadata, decoded.Source, decoded.EventID)
	note := record.NewStore().NoteFailure
	if outcome.settled {
		note = record.NewStore().NoteOpenFailure
	}
	var givenUp, givingUp, dropping bool
	err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		owner, unowned, err := ownerOfFailedEvent(ctx, tx, failing, decoded)
		if err != nil {
			return err
		}
		if unowned && (outcome.dropUnowned || droppedAtOnce(failing)) {
			dropping = true
			return r.dropFailedEvent(ctx, tx, message, metadata, failing, r.mayHaveFailed(metadata), lastError)
		}
		failure, err := note(ctx, tx, failing, int(delivered), lastError, now)
		if err != nil || !failure.OnRecord() {
			return err
		}
		var reason record.IntakeGiveUpReason
		switch {
		case failure.GivenUp():
			givenUp = true
			return nil
		case !stopping && giveUpDue(delivered, failure.FirstFailedAt, now, spec):
			reason = record.GiveUpBound
		case retention:
			reason = record.GiveUpRetention
		default:
			return nil
		}
		givingUp = true
		if unowned {
			return r.dropAtGiveUp(ctx, tx, message, metadata, failing, reason, lastError)
		}
		return r.giveUpOpen(ctx, tx, metadata, failure.ID, owner, reason, lastError, now)
	})
	switch {
	case givenUp:
		return true, nil
	case err == nil:
		return givingUp || dropping, nil
	case givingUp && !stopping:
		return false, errors.Join(err, store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := note(ctx, tx, failing, int(delivered), lastError, now)
			return err
		}))
	}
	return false, err
}

func (r consumerRun) giveUpOpen(ctx context.Context, tx pgx.Tx, metadata *jetstream.MsgMetadata, id int64, owner failedEventOwner, reason record.IntakeGiveUpReason, lastError string, now time.Time) error {
	given, gaveUp, err := record.NewStore().GiveUpIntakeMessage(ctx, tx, r.spec.Project, id, reason, lastError, now)
	if err != nil {
		return err
	}
	if !gaveUp {
		return fmt.Errorf("intake record %d was no open failure to give up", id)
	}
	return r.recordGiveUp(ctx, tx, metadata, given, owner, now, lastError)
}

// dropAtGiveUp drops, at its give-up, a failed event that no one owns. Its open failure is
// deleted, so no record is kept and nobody is told, and the dropped warning names the give-up's
// reason. The message is terminated as a given-up one is: its stream position is recorded, and the
// give-up of a Dispatch issue event still has the daemon read the issue from Dispatch, since the lost
// event can be the one that brings its issue into a Legion tree.
func (r consumerRun) dropAtGiveUp(ctx context.Context, tx pgx.Tx, message jetstream.Msg, metadata *jetstream.MsgMetadata,
	failing record.IntakeMessage, reason record.IntakeGiveUpReason, why string) error {
	if err := r.position(metadata, false).record(ctx, tx); err != nil {
		return err
	}
	if err := r.dropFailedEvent(ctx, tx, message, metadata, failing, true, why, "reason", string(reason)); err != nil {
		return err
	}
	wakeOnGiveUps(ctx, r.spec, []record.IntakeFailure{{IntakeMessage: failing}})
	return nil
}

func (r consumerRun) noteFailed(message jetstream.Msg, decoded decodedMessage, step string, err error) {
	logMessage(r.spec.Logger, slog.LevelWarn, "intake: the give-up record of a delivery was not written; the delivery goes on without it", message,
		"step", step, "event_id", decoded.EventID, "error", err)
}

func (r consumerRun) recordGiveUp(ctx context.Context, tx pgx.Tx, metadata *jetstream.MsgMetadata, given record.IntakeFailure, owner failedEventOwner, now time.Time, whole string, attributes ...any) error {
	if err := r.position(metadata, false).record(ctx, tx); err != nil {
		return err
	}
	if err := queueGiveUpNotice(ctx, tx, r.spec, given, owner, now); err != nil {
		return err
	}
	wakeOnGiveUps(ctx, r.spec, []record.IntakeFailure{given})
	delivered := metadata.NumDelivered
	pg.OnCommit(ctx, func() { logGiveUp(r.spec.Logger, given, delivered, whole, attributes...) })
	return nil
}

func queueGiveUpNotice(ctx context.Context, tx pgx.Tx, spec ConsumerSpec, given record.IntakeFailure, owner failedEventOwner, now time.Time) error {
	if owner.issue == "" {
		return nil
	}
	reason := fmt.Sprintf("Legion could not process this event and stopped retrying it. Read the failure with `legion intake`.\n\n"+
		"Record %d, consumer %s, subject %s, stream sequence %d, event ID %q, deliveries %d, reason %s.",
		given.ID, given.Consumer, storetext.Text(given.Subject), given.StreamSeq, given.EventID, given.Deliveries, given.GiveUpReason)
	row, err := record.NewOutboxRow(owner.issue, record.Notice{
		Kind: record.EventGivenUpNotice, Role: owner.role, Claim: owner.claim, Reason: reason,
	}, now)
	if err != nil {
		return err
	}
	if err := record.NewStore().Enqueue(ctx, tx, row); err != nil {
		return err
	}
	if spec.WakeOutbox != nil {
		pg.OnCommit(ctx, func() { spec.WakeOutbox(owner.issue, record.OutboxKindNotice) })
	}
	return nil
}

func wakeOnGiveUps(ctx context.Context, spec ConsumerSpec, given []record.IntakeFailure) {
	if spec.DispatchGivenUp == nil {
		return
	}
	dispatch := dispatchConsumerName(spec.Project)
	privateDispatch := consumernames.DaemonConsumerName(spec.Project, consumernames.DaemonPrivateDispatch)
	var issues []string
	for _, failure := range given {
		issue, _, ok := subjectforms.IssueEventKey(intakeSubject(spec.Project, failure.Subject))
		if ok && (failure.Consumer == dispatch || failure.Consumer == privateDispatch) && !slices.Contains(issues, issue) {
			issues = append(issues, issue)
		}
	}
	if len(issues) != 0 {
		pg.OnCommit(ctx, func() {
			for _, issue := range issues {
				spec.DispatchGivenUp(issue)
			}
		})
	}
}

func logGiveUp(logger *slog.Logger, given record.IntakeFailure, delivered uint64, whole string, attributes ...any) {
	logger.Error(giveUpLine, append([]any{
		"project", given.Project, "consumer", given.Consumer, "subject", storetext.Text(given.Subject), "stream_seq", given.StreamSeq,
		"stored_at", given.StoredAt.Format(time.RFC3339Nano), "event_id", given.EventID, "delivered", delivered,
		"first_failed_at", given.FirstFailedAt.Format(time.RFC3339Nano), "reason", string(given.GiveUpReason), "record", given.ID,
		"error", given.LastError,
	}, attributes...)...)
	storetext.LogWhole(logger, giveUpErrorInFull, whole, "record", given.ID, "consumer", given.Consumer, "stream_seq", given.StreamSeq)
}

func (r consumerRun) terminate(message jetstream.Msg, metadata *jetstream.MsgMetadata) bool {
	if err := message.Term(); err != nil {
		logMessage(r.spec.Logger, slog.LevelError, "intake: a given-up message was not terminated; it comes back and is terminated then", message, "error", err)
		return false
	}
	eventline.NewDurableAck(metadata.Consumer, message.Subject(), metadata, eventline.AckGiveUp).Write()
	r.settle(metadata)
	return true
}

type failureSweep struct {
	spec  ConsumerSpec
	pool  store.TxPool
	info  func(context.Context, string) (*jetstream.ConsumerInfo, error)
	names []string
	// retired names the consumers an earlier release read with and no consumer reads with now. No
	// delivery comes to end an open failure of one, so each pass drops them.
	retired  []string
	previous map[string]sweptPass
}

type sweptPass struct {
	at     time.Time
	listed map[int64]bool
}

func (c *Consumers) failureSweep() *failureSweep {
	names := make([]string, len(c.lanes))
	for i := range c.lanes {
		names[i] = c.lanes[i].progress.name
	}
	return &failureSweep{spec: c.spec, pool: c.pool, info: c.consumerInfo, names: names, retired: retiredConsumerNames(c.spec.Project)}
}

// retiredConsumerNames names the one consumer an earlier release read with whose open failures the
// sweep drops: the GitHub consumer. It read only GitHub events, and no Legion issue owns one
// (gitHubEvent).
func retiredConsumerNames(project string) []string {
	return []string{githubConsumerName(project)}
}

func (c *Consumers) sweepFailures(ctx context.Context) error {
	return c.failureSweep().run(ctx, c.sweepEvery)
}

func (s *failureSweep) run(ctx context.Context, every time.Duration) error {
	ctx = pg.Worker(ctx, pg.ClassSupervise)
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			s.pass(ctx)
		}
	}
}

func (s *failureSweep) pass(ctx context.Context) {
	if s.previous == nil {
		s.previous = map[string]sweptPass{}
	}
	for _, name := range s.retired {
		s.dropRetired(ctx, name)
	}
	for _, name := range s.names {
		if pass, ok := s.sweepConsumer(ctx, name); ok {
			s.previous[name] = pass
		}
	}
}

// dropRetired drops the open failures of a retired consumer, with the dropped warning for each. A
// record the consumer gave up stays for an operator.
func (s *failureSweep) dropRetired(ctx context.Context, consumer string) {
	spec := s.spec
	var dropped []record.IntakeFailure
	if err := store.Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		dropped, err = record.DropOpenIntakeFailures(ctx, tx, spec.Project, consumer)
		return err
	}); err != nil {
		if ctx.Err() == nil {
			spec.Logger.Warn("intake: the failure sweep could not drop the open failures of a retired consumer; the next pass tries again",
				"consumer", consumer, "error", err)
		}
		return
	}
	for _, failure := range dropped {
		spec.Logger.Warn(droppedFailedEventLine, "consumer", failure.Consumer, "subject", storetext.Text(failure.Subject),
			"stream_seq", failure.StreamSeq, "event_id", failure.EventID, "retired", true, "error", failure.LastError)
	}
}

func (s *failureSweep) sweepConsumer(ctx context.Context, name string) (sweptPass, bool) {
	spec := s.spec
	at := spec.Clock.Now()
	read, cancel := context.WithTimeout(ctx, consumerLagBound)
	info, err := s.info(read, name)
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			spec.Logger.Warn("intake: the failure sweep could not read a consumer's ack floor", "consumer", name, "error", err)
		}
		return sweptPass{}, false
	}
	floor := info.AckFloor.Stream
	pass := sweptPass{at: at, listed: map[int64]bool{}}
	if floor == 0 {
		return pass, true
	}
	records := record.NewStore()
	var listed []record.OpenFailure
	if err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var listErr error
		listed, listErr = records.ListPassedFailures(ctx, tx, spec.Project, name, floor)
		return listErr
	}); err != nil {
		if ctx.Err() == nil {
			spec.Logger.Warn("intake: the failure sweep could not list a consumer's open failures", "consumer", name, "error", err)
		}
		return sweptPass{}, false
	}
	previous := s.previous[name]
	var passed []int64
	for _, failure := range listed {
		pass.listed[failure.ID] = true
		if previous.listed[failure.ID] {
			passed = append(passed, failure.ID)
		}
	}
	if len(passed) == 0 {
		return pass, true
	}
	if err := s.giveUpPassed(ctx, passed, previous.at, floor); err != nil {
		if ctx.Err() == nil {
			spec.Logger.Warn("intake: the failure sweep could not give up the open failures a consumer moved past; the next pass tries again",
				"consumer", name, "error", err)
		}
		return sweptPass{}, false
	}
	return pass, true
}

func (s *failureSweep) giveUpPassed(ctx context.Context, passed []int64, listedAt time.Time, floor uint64) error {
	spec := s.spec
	now := spec.Clock.Now()
	project, err := claim.ProjectToken(spec.Project)
	if err != nil {
		return err
	}
	return store.Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		given, err := record.NewStore().SweepPassedFailures(ctx, tx, spec.Project, passed, listedAt, now)
		if err != nil {
			return err
		}
		kept := given[:0]
		for _, failure := range given {
			if intakeSubject(failure.Project, failure.Subject) == legionWakeSubject || failure.Consumer == handoffConsumerName(project) {
				failure.Payload, err = record.ReadIntakeFailurePayload(ctx, tx, failure)
				if err != nil {
					return err
				}
			}
			owner, unowned, err := ownerOfFailedEvent(ctx, tx, failure.IntakeMessage, decodedMessage{})
			if err != nil {
				return err
			}
			if unowned {
				if err := record.DropSweptIntakeFailure(ctx, tx, failure); err != nil {
					return err
				}
				pg.OnCommit(ctx, func() {
					spec.Logger.Warn(droppedFailedEventLine, "consumer", failure.Consumer, "subject", storetext.Text(failure.Subject),
						"stream_seq", failure.StreamSeq, "event_id", failure.EventID, "ack_floor", floor)
				})
				continue
			}
			if err := queueGiveUpNotice(ctx, tx, spec, failure, owner, now); err != nil {
				return err
			}
			kept = append(kept, failure)
		}
		wakeOnGiveUps(ctx, spec, kept)
		pg.OnCommit(ctx, func() {
			for _, failure := range kept {
				logGiveUp(spec.Logger, failure, uint64(failure.Deliveries), failure.LastError, "ack_floor", floor)
			}
		})
		return nil
	})
}

type failedEventOwner struct {
	issue string
	claim claim.Token
	role  claim.Role
}

func ownerOfFailedEvent(ctx context.Context, tx pgx.Tx, message record.IntakeMessage, decoded decodedMessage) (owner failedEventOwner, unowned bool, err error) {
	if gitHubEvent(message) {
		return failedEventOwner{}, true, nil
	}
	subject := intakeSubject(message.Project, message.Subject)
	if strings.HasPrefix(subject, subjectforms.IssueTopicPrefix) {
		key, _, named := subjectforms.IssueEventKey(subject)
		if !named {
			return failedEventOwner{}, true, nil
		}
		if !projectIssueKey(key, message.Project) {
			_, watched := decoded.Fact.(ForeignIssue)
			return failedEventOwner{}, !watched && !strings.HasPrefix(message.EventID, rankEventID(message.Project, "")), nil
		}
		issue, err := record.NewStore().Issue(ctx, tx, key)
		if err != nil {
			return failedEventOwner{}, false, err
		}
		if issue == nil || issue.Project != message.Project {
			return failedEventOwner{}, true, nil
		}
		return failedEventOwner{issue: key, role: claim.RoleArchitect}, false, nil
	}
	project, err := claim.ProjectToken(message.Project)
	if err != nil {
		return failedEventOwner{}, false, err
	}
	if !agentEvent(message, project) {
		return failedEventOwner{}, !projectEvent(subject), nil
	}
	owner, found, err := failedEventClaim(ctx, tx, message, decoded, project)
	return owner, err == nil && !found, err
}

// gitHubEvent says the failed message is a GitHub notification. No Legion issue owns one: no intake
// consumer reads a GitHub subject and decodeMessage refuses it, so no fact of it names an issue or
// can bring one into the workflow. Its failure is dropped at once, whatever failed: no retry, no
// record and no notice. A GitHub event that reaches an agent comes as a hand-off on the daemon's own
// subject, which the hand-off's target session owns.
func gitHubEvent(message record.IntakeMessage) bool {
	return strings.HasPrefix(intakeSubject(message.Project, message.Subject), subjectforms.GithubTopicPrefix)
}

// agentEvent says the failed message is for one agent: a wake report, on the shared wake subject or
// one of the project's own, a hand-off, or a stored notice about a message for a role. The claim that
// holds the role or the session it names owns it, or for the controller an operator launched, the
// project's controllers row (failedEventClaim). Where neither holds it, nobody does.
func agentEvent(message record.IntakeMessage, project string) bool {
	return intakeSubject(message.Project, message.Subject) == legionWakeSubject || message.Consumer == handoffConsumerName(project) ||
		strings.HasPrefix(message.Subject, keptNoticePrefix)
}

// projectEvent says subject, read as the intake reads it (intakeSubject), is a Dispatch project event
// the intake reads for ranks: notifications.dispatch.project.<project>.project.updated or
// .project.access_changed. The project owns it: its failure keeps its record and is retried. Every
// other event that names no issue and is for no agent has no owner.
func projectEvent(subject string) bool {
	rest, found := strings.CutPrefix(subject, projectTopicPrefix)
	return found && slices.ContainsFunc(projectRankEventTypes, func(eventType string) bool {
		key, found := strings.CutSuffix(rest, "."+eventType)
		return found && claim.IsProjectKey(key)
	})
}

// droppedAtOnce says a failed event that no one owns is dropped at its first failure, whatever failed:
// a GitHub event, a wake report, hand-off or stored notice that no claim holds, or any other event that
// names no issue and is no project event. A Dispatch issue event that no Legion issue owns waits until
// the intake read it back from Dispatch, since until then a later delivery can still bring its issue
// into a Legion tree (messageOutcome.droppingUnowned).
func droppedAtOnce(message record.IntakeMessage) bool {
	return !strings.HasPrefix(intakeSubject(message.Project, message.Subject), subjectforms.IssueTopicPrefix)
}

// failedEventClaim finds the claim that holds the role or the session an agent's event names, and
// whether one does. The owner it returns names no issue where the claim holds none of the project's,
// as the project's controller does: nobody is told of that event's give-up. Where no claim holds it,
// the controller an operator launched holds the controller's role and the session it registered in
// the project's controllers row, with no issue either.
//
// A hand-off the daemon cannot trust (handoffOn) is for the session its subject names. A claim that
// holds that session owns it, with no issue, so nobody is told of its give-up.
func failedEventClaim(ctx context.Context, tx pgx.Tx, message record.IntakeMessage, decoded decodedMessage, project string) (failedEventOwner, bool, error) {
	var session, role string
	var untrusted bool
	switch {
	case intakeSubject(message.Project, message.Subject) == legionWakeSubject:
		wake, ok := decoded.Fact.(ListenerWake)
		if !ok {
			var envelope envoyEnvelope
			if json.Unmarshal(message.Payload, &envelope) == nil && envelope.Source == "envoy" {
				fact, _ := decodeListenerWake(envelope.EventID, message.Project, envelope.Payload)
				wake, _ = fact.(ListenerWake)
			}
		}
		switch wake.Kind {
		case ListenerWakeRole:
			role = wake.Role
		case ListenerWakeAgent, ListenerWakeFollowed:
			session = wake.Session
		}
	case message.Consumer == handoffConsumerName(project):
		if handoff, err := handoffOn(message.Subject, project, message.Payload); err == nil {
			session = handoff.TargetSession
		} else if named, ok := handoffSubjectSession(message.Subject, project); ok {
			session, untrusted = named, true
		}
	case strings.HasPrefix(message.Subject, keptNoticePrefix):
		role = keptNoticeRole(message.Subject, message.Project)
	}
	if role == "" && session == "" {
		return failedEventOwner{}, false, nil
	}
	pods, err := new(store.Store).PodRecordsOf(message.Project)
	if err != nil {
		return failedEventOwner{}, false, err
	}
	var recipient supervise.Claim
	var found bool
	if role != "" {
		recipient, found, err = pods.ClaimByToken(ctx, tx, role)
	} else {
		recipient, found, err = pods.ClaimBySession(ctx, tx, session)
	}
	if err != nil {
		return failedEventOwner{}, false, err
	}
	if !found {
		held, err := operatorControllerHolds(ctx, tx, message.Project, project, role, session)
		return failedEventOwner{}, held, err
	}
	if untrusted || !claim.KeyOfProject(message.Project, recipient.Issue) {
		return failedEventOwner{}, untrusted, nil
	}
	return failedEventOwner{issue: recipient.Issue, claim: recipient.Token, role: recipient.Role}, true, nil
}

// operatorControllerHolds says the controller an operator launched for projectKey, whose token is
// project, holds role or session: it holds no claim, and the project's controllers row names the
// session it registered. A row that no controller registered with names no session and holds nothing.
func operatorControllerHolds(ctx context.Context, tx pgx.Tx, projectKey, project, role, session string) (bool, error) {
	if role != "" && role != string(claim.ControllerToken(project)) {
		return false, nil
	}
	registered, err := record.NewStore().ControllerSession(ctx, tx, projectKey)
	if err != nil || registered == "" {
		return false, err
	}
	return role != "" || session == registered, nil
}

// keptNoticeRole reads, from the subject of a stored notice to project's daemon,
// notifications.envoy.kept.daemon.<project>.<role>, the role of the project that the notice's message
// was for. It is empty where the subject names no role of the project.
func keptNoticeRole(subject, project string) string {
	lane, found := strings.CutPrefix(subject, keptNoticePrefix+project+".")
	if !found {
		return ""
	}
	role, ours := roleOfProject(lane, project)
	if !ours {
		return ""
	}
	return role
}

func mayEnterWorkflow(fact Fact) bool {
	issue, ok := fact.(DispatchIssue)
	return ok && (issue.HandedOver || issue.AdmissionBound())
}
