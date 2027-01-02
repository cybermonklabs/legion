package intake

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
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
)

const (
	defaultNakDelayCap      = 5 * time.Minute
	defaultGiveUpDeliveries = 21
	defaultGiveUpAfter      = time.Hour
	defaultRetentionMargin  = time.Minute
	failureSweepEvery       = time.Minute
	stopGiveUpBound         = 2 * time.Second
	ownedFailureTellBound   = 2 * time.Second
)

const (
	giveUpLine        = "intake: a message was given up"
	giveUpErrorInFull = "intake: a given-up message's error in full; the record and the give-up line keep its start"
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

const ownedFailureToldSource = "intake-owned-failure-told"

func (r consumerRun) tellOwnedFailure(ctx context.Context, message jetstream.Msg, metadata *jetstream.MsgMetadata, issue string, cause error) {
	now := r.spec.Clock.Now()
	if !claim.KeyOfProject(r.spec.Project, issue) || !giveUpDue(metadata.NumDelivered, metadata.Timestamp, now, r.spec) {
		return
	}
	ctx, cancel := context.WithTimeout(pg.Worker(ctx, pg.ClassSupervise), ownedFailureTellBound)
	defer cancel()
	if r.spec.ArchitectTakesNotice != nil {
		takes, err := r.spec.ArchitectTakesNotice(ctx, issue)
		if err != nil {
			logMessage(r.spec.Logger, slog.LevelWarn, "intake: the architect was not told of an event that keeps failing; the next delivery tells it", message,
				"issue", issue, "error", err)
			return
		}
		if !takes {
			logMessage(r.spec.Logger, slog.LevelInfo, "intake: no architect can take the notice of an event that keeps failing now; a later delivery tells it", message,
				"issue", issue)
			return
		}
	}
	event := fmt.Sprintf("%s/%d/%s", metadata.Consumer, metadata.Sequence.Stream, metadata.Timestamp.UTC().Format(time.RFC3339Nano))
	reason := fmt.Sprintf("Legion could not apply an event of %s for an hour and keeps trying: %d deliveries failed since Dispatch stored it at %s. "+
		"Until it applies, what Legion holds of %s can be out of date. You get no other notice of this event. "+
		"Consumer %s, subject %s, stream sequence %d. The last error: %s",
		issue, metadata.NumDelivered, metadata.Timestamp.UTC().Format(time.RFC3339), issue,
		metadata.Consumer, storetext.Text(message.Subject()), metadata.Sequence.Stream, storetext.FarSideError(cause.Error()))
	told := false
	err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		told = false
		records := record.NewStore()
		owned, err := records.Issue(ctx, tx, issue)
		if err != nil || owned == nil {
			return err
		}
		if told, err = records.MarkProcessed(ctx, tx, ownedFailureToldSource, event); err != nil || !told {
			return err
		}
		row, err := record.NewOutboxRow(issue, record.Notice{Kind: record.MessageRefusedNotice, Role: claim.RoleArchitect, Reason: reason}, now)
		if err != nil {
			return err
		}
		return records.Enqueue(ctx, tx, row)
	})
	if err != nil {
		logMessage(r.spec.Logger, slog.LevelWarn, "intake: the architect was not told of an event that keeps failing; the next delivery tells it", message,
			"issue", issue, "error", err)
		return
	}
	if told && r.spec.WakeOutbox != nil {
		r.spec.WakeOutbox(issue, record.OutboxKindNotice)
	}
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
	givenUp := false
	err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		given, recorded, err := record.NewStore().RecordUndecodable(ctx, tx, r.intakeMessage(message, metadata, "", ""), int(metadata.NumDelivered), decodeErr.Error(), now)
		if err != nil {
			return err
		}
		if !recorded {
			givenUp = true
			return nil
		}
		return r.recordGiveUp(ctx, tx, metadata, given, decodeErr.Error(), attributes...)
	})
	if givenUp {
		return true, nil
	}
	return err == nil, err
}

func (r consumerRun) noteRedelivery(ctx context.Context, message jetstream.Msg, metadata *jetstream.MsgMetadata, decoded decodedMessage) (decided, handled bool) {
	spec := r.spec
	delivered := metadata.NumDelivered
	ctx = pg.Worker(ctx, pg.ClassSupervise)
	now := spec.Clock.Now()
	var givenUp, givingUp bool
	err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		failure, err := record.NewStore().NoteRedelivery(ctx, tx, r.intakeMessage(message, metadata, decoded.Source, decoded.EventID), int(delivered), now)
		if err != nil {
			return err
		}
		switch {
		case failure.GivenUp():
			givenUp = true
		case uint64(failure.EndedDelivery) < delivered-1 && giveUpDue(delivered-1, failure.FirstFailedAt, now, spec):
			givingUp = true
			return r.giveUpOpen(ctx, tx, metadata, failure.ID, record.GiveUpDidNotEnd, didNotEndError(delivered-1, failure.LastError), now)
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
	var givenUp, givingUp bool
	err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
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
		return r.giveUpOpen(ctx, tx, metadata, failure.ID, reason, lastError, now)
	})
	switch {
	case givenUp:
		return true, nil
	case err == nil:
		return givingUp, nil
	case givingUp && !stopping:
		return false, errors.Join(err, store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := note(ctx, tx, failing, int(delivered), lastError, now)
			return err
		}))
	}
	return false, err
}

func (r consumerRun) giveUpOpen(ctx context.Context, tx pgx.Tx, metadata *jetstream.MsgMetadata, id int64, reason record.IntakeGiveUpReason, lastError string, now time.Time) error {
	given, gaveUp, err := record.NewStore().GiveUpIntakeMessage(ctx, tx, r.spec.Project, id, reason, lastError, now)
	if err != nil {
		return err
	}
	if !gaveUp {
		return fmt.Errorf("intake record %d was no open failure to give up", id)
	}
	return r.recordGiveUp(ctx, tx, metadata, given, lastError)
}

func (r consumerRun) noteFailed(message jetstream.Msg, decoded decodedMessage, step string, err error) {
	logMessage(r.spec.Logger, slog.LevelWarn, "intake: the give-up record of a delivery was not written; the delivery goes on without it", message,
		"step", step, "event_id", decoded.EventID, "error", err)
}

func (r consumerRun) recordGiveUp(ctx context.Context, tx pgx.Tx, metadata *jetstream.MsgMetadata, given record.IntakeFailure, whole string, attributes ...any) error {
	if err := r.position(metadata, false).record(ctx, tx); err != nil {
		return err
	}
	wakeOnGiveUps(ctx, r.spec, []record.IntakeFailure{given})
	delivered := metadata.NumDelivered
	pg.OnCommit(ctx, func() { logGiveUp(r.spec.Logger, given, delivered, whole, attributes...) })
	return nil
}

func wakeOnGiveUps(ctx context.Context, spec ConsumerSpec, given []record.IntakeFailure) {
	if spec.WakeOutbox != nil {
		var noticed []string
		for _, failure := range given {
			if issue, ok := record.GiveUpIssue(spec.Project, failure.Subject); ok && failure.NoticeID != 0 && !slices.Contains(noticed, issue) {
				noticed = append(noticed, issue)
			}
		}
		if len(noticed) != 0 {
			pg.OnCommit(ctx, func() {
				for _, issue := range noticed {
					spec.WakeOutbox(issue, record.OutboxKindNotice)
				}
			})
		}
	}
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
		"record_kept", !given.Dropped, "error", given.LastError,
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
	spec     ConsumerSpec
	pool     store.TxPool
	info     func(context.Context, string) (*jetstream.ConsumerInfo, error)
	names    []string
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
	return &failureSweep{spec: c.spec, pool: c.pool, info: c.consumerInfo, names: names}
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
	for _, name := range s.names {
		if pass, ok := s.sweepConsumer(ctx, name); ok {
			s.previous[name] = pass
		}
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
	return store.Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		given, err := record.NewStore().SweepPassedFailures(ctx, tx, spec.Project, passed, listedAt, now)
		if err != nil {
			return err
		}
		wakeOnGiveUps(ctx, spec, given)
		pg.OnCommit(ctx, func() {
			for _, failure := range given {
				logGiveUp(spec.Logger, failure, uint64(failure.Deliveries), failure.LastError, "ack_floor", floor)
			}
		})
		return nil
	})
}
