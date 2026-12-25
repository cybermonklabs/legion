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
	"github.com/sjawhar/envoy/subjectforms"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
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
	giveUpLine        = "intake: a message was given up"
	giveUpErrorInFull = "intake: a given-up message's error in full; the record and the give-up line keep its start"
	droppedEventLine  = "intake: a failed issue event that names no Legion issue was dropped"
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

func giveUpDue(delivered uint64, firstFailed, now time.Time, spec ConsumerSpec) bool {
	return delivered >= uint64(spec.GiveUpDeliveries) && now.Sub(firstFailed) >= spec.GiveUpAfter
}

func retentionEnds(stored, next time.Time, maxAge, margin time.Duration) bool {
	return maxAge > 0 && stored.Add(maxAge-margin).Before(next)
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
	spec         ConsumerSpec
	repositories []ghrepo.Repository
	links        *linkIndex
	pool         store.TxPool
	maxAge       time.Duration
	created      time.Time
	names        *issueNames
	remade       *remadeFailures
	refused      *RecentKeys[string]
	applied      *appliedEvents
}

type failedEventOwner struct {
	Issue string
	Claim claim.Token
	Role  claim.Role
}

func ownerOfFailedEvent(ctx context.Context, tx pgx.Tx, failing record.IntakeMessage, decoded decodedMessage) (owner failedEventOwner, namesNoLegionIssue bool, err error) {
	token, err := claim.ProjectToken(failing.Project)
	if err != nil {
		return failedEventOwner{}, false, err
	}
	if failing.Subject == legionWakeSubject || failing.Consumer == handoffConsumerName(token) {
		owner, err := ownerClaimOfFailedEvent(ctx, tx, failing, decoded, token)
		return owner, false, err
	}
	if !strings.HasPrefix(failing.Subject, subjectforms.IssueTopicPrefix) {
		return failedEventOwner{}, false, nil
	}
	key, _, named := subjectforms.IssueEventKey(failing.Subject)
	if !named {
		return failedEventOwner{}, true, nil
	}
	if !projectIssueKey(key, failing.Project) {
		_, watchedRank := decoded.Fact.(ForeignIssue)
		return failedEventOwner{}, !watchedRank && !strings.HasPrefix(failing.EventID, rankEventID(failing.Project, "")), nil
	}
	issue, err := record.NewStore().Issue(ctx, tx, key)
	if err != nil {
		return failedEventOwner{}, false, err
	}
	if issue == nil || issue.Project != failing.Project {
		return failedEventOwner{}, true, nil
	}
	return failedEventOwner{Issue: key, Role: claim.RoleArchitect}, false, nil
}

func ownerClaimOfFailedEvent(ctx context.Context, tx pgx.Tx, failing record.IntakeMessage, decoded decodedMessage, token string) (failedEventOwner, error) {
	var session, role string
	if failing.Subject == legionWakeSubject {
		wake, ok := decoded.Fact.(ListenerWake)
		if !ok {
			var envelope envoyEnvelope
			if json.Unmarshal(failing.Payload, &envelope) == nil && envelope.Source == "envoy" {
				fact, _ := decodeListenerWake(envelope.EventID, failing.Project, envelope.Payload)
				wake, _ = fact.(ListenerWake)
			}
		}
		switch wake.Kind {
		case ListenerWakeRole:
			role = wake.Role
		case ListenerWakeAgent, ListenerWakeFollowed:
			session = wake.Session
		}
	} else if handoff, err := handoffOn(failing.Subject, token, failing.Payload); err == nil {
		session = handoff.TargetSession
	}
	if session == "" && role == "" {
		return failedEventOwner{}, nil
	}
	pods, err := new(store.Store).PodRecordsOf(failing.Project)
	if err != nil {
		return failedEventOwner{}, err
	}
	var named supervise.Claim
	var found bool
	if role != "" {
		named, found, err = pods.ClaimByToken(ctx, tx, role)
	} else {
		named, found, err = pods.ClaimBySession(ctx, tx, session)
	}
	if err != nil || !found {
		return failedEventOwner{}, err
	}
	return failedEventOwner{Issue: named.Issue, Claim: named.Token, Role: named.Role}, nil
}

func mayEnterWorkflow(fact Fact) bool {
	issue, ok := fact.(DispatchIssue)
	return ok && (issue.HandedOver || issue.AdmissionBound())
}

func queueGivenUpNotice(ctx context.Context, tx pgx.Tx, given record.IntakeFailure, owner failedEventOwner, now time.Time,
	enqueue func(context.Context, pgx.Tx, record.OutboxRow) error) error {
	if owner.Issue == "" {
		return nil
	}
	if enqueue == nil {
		enqueue = record.NewStore().Enqueue
	}
	reason := fmt.Sprintf("Legion could not process this event and stopped retrying it. Read the record with `legion intake` and act on the event yourself if it matters.\n\n"+
		"Record %d; consumer %s; subject %s; stream sequence %d; event ID %q; deliveries %d; reason %s.",
		given.ID, given.Consumer, storetext.Text(given.Subject), given.StreamSeq, given.EventID, given.Deliveries, given.GiveUpReason)
	row, err := record.NewOutboxRow(owner.Issue, record.Notice{
		Kind: record.EventGivenUpNotice, Role: owner.Role, Claim: owner.Claim, Reason: reason,
	}, now)
	if err != nil {
		return err
	}
	return enqueue(ctx, tx, row)
}

func (r consumerRun) logDropped(message jetstream.Msg, metadata *jetstream.MsgMetadata, eventID, why string, attributes ...any) {
	logMessage(r.spec.Logger, slog.LevelWarn, droppedEventLine, message, append([]any{
		"event_id", eventID, "delivered", deliveredCount(metadata), "error", why}, attributes...)...)
}

func (r consumerRun) streamMessage(ctx context.Context, message jetstream.Msg, metadata *jetstream.MsgMetadata) context.Context {
	if metadata == nil {
		return ctx
	}
	return withStreamMessage(ctx, streamMessage{project: r.spec.Project, point: StreamPoint{Created: r.created, Seq: metadata.Sequence.Stream},
		renames: r.spec.Renames, at: r.spec.Clock.Now(), message: func() record.IntakeMessage { return r.intakeMessage(message, metadata, "", "") }})
}

func logicalConsumer(metadata *jetstream.MsgMetadata) string {
	return consumernames.LogicalOf(metadata.Consumer)
}

func (r consumerRun) intakeMessage(message jetstream.Msg, metadata *jetstream.MsgMetadata, source, eventID string) record.IntakeMessage {
	return record.IntakeMessage{Project: r.spec.Project, Consumer: logicalConsumer(metadata), Subject: message.Subject(),
		StreamSeq: metadata.Sequence.Stream, StreamCreated: r.created, StoredAt: metadata.Timestamp, Headers: record.IntakeHeaders(message.Headers()),
		Payload: message.Data(), EventSource: source, EventID: eventID}
}

func (r consumerRun) mayHaveFailed(metadata *jetstream.MsgMetadata) bool {
	return metadata != nil && (metadata.NumDelivered >= 2 || r.remade.has(logicalConsumer(metadata), metadata.Sequence.Stream))
}

func (r consumerRun) position(metadata *jetstream.MsgMetadata, mayHaveFailed bool) *streamPosition {
	if metadata == nil {
		return nil
	}
	return &streamPosition{project: r.spec.Project, consumer: logicalConsumer(metadata), seq: metadata.Sequence.Stream,
		time: metadata.Timestamp, openFailure: mayHaveFailed}
}

func (r consumerRun) cleared(ctx context.Context, metadata *jetstream.MsgMetadata) {
	ctx = pg.Worker(ctx, pg.ClassSupervise)
	consumer := logicalConsumer(metadata)
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := record.NewStore().ClearIntakeFailure(ctx, tx, r.spec.Project, consumer, metadata.Sequence.Stream, metadata.Timestamp)
		return err
	}); err != nil {
		r.spec.Logger.Warn("intake: the open failure of a message acknowledged with no transaction was not deleted; the sweep may give it up",
			"consumer", consumer, "stream_seq", metadata.Sequence.Stream, "error", err)
		return
	}
	r.remade.forget(consumer, metadata.Sequence.Stream)
}

func (r consumerRun) undecodable(ctx context.Context, message jetstream.Msg, metadata *jetstream.MsgMetadata, decodeErr error) bool {
	spec := r.spec
	delivered := deliveredCount(metadata)
	if metadata == nil {
		nakResolve(spec, message, delivered, "", nakOutcome("a message that does not decode has no metadata to record it under",
			"nak the message that does not decode", decodeErr))
		return false
	}
	terminate, dropped, err := r.recordUndecodable(pg.Worker(ctx, pg.ClassSupervise), message, metadata, decodeErr)
	if dropped {
		var attributes []any
		if errors.Is(decodeErr, errIssueNameInNeitherForm) {
			attributes = append(attributes, "neither_form_count", r.names.neither.Add(1))
		}
		r.logDropped(message, metadata, "", decodeErr.Error(), attributes...)
	}
	if terminate {
		return termMessage(spec.Logger, message)
	}
	nakResolve(spec, message, delivered, "", nakOutcome("record the give-up of a message that does not decode",
		"nak the message that does not decode", errors.Join(err, decodeErr)))
	return false
}

func (r consumerRun) recordUndecodable(ctx context.Context, message jetstream.Msg, metadata *jetstream.MsgMetadata, decodeErr error) (terminate, dropped bool, err error) {
	now := r.spec.Clock.Now()
	failing := r.intakeMessage(message, metadata, "", "")
	givenUp := false
	err = store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		owner, namesNoLegionIssue, err := ownerOfFailedEvent(ctx, tx, failing, decodedMessage{})
		if err != nil {
			return err
		}
		if namesNoLegionIssue {
			dropped = true
			return r.clearDropped(ctx, tx, metadata)
		}
		given, recorded, err := record.NewStore().RecordUndecodable(ctx, tx, failing, int(metadata.NumDelivered), decodeErr.Error(), now)
		if err != nil {
			return err
		}
		if !recorded {
			givenUp = true
			return nil
		}
		return r.recordGiveUp(ctx, tx, metadata, given, owner, now, decodeErr.Error())
	})
	switch {
	case givenUp:
		return true, false, nil
	case err != nil:
		return false, false, err
	}
	return true, dropped, nil
}

func (r consumerRun) clearDropped(ctx context.Context, tx pgx.Tx, metadata *jetstream.MsgMetadata) error {
	if !r.mayHaveFailed(metadata) {
		return nil
	}
	_, err := record.NewStore().ClearIntakeFailure(ctx, tx, r.spec.Project, logicalConsumer(metadata), metadata.Sequence.Stream, metadata.Timestamp)
	return err
}

func (r consumerRun) noteRedelivery(ctx context.Context, message jetstream.Msg, metadata *jetstream.MsgMetadata, decoded decodedMessage) (decided, handled bool) {
	spec := r.spec
	delivered := metadata.NumDelivered
	ctx = pg.Worker(ctx, pg.ClassSupervise)
	now := spec.Clock.Now()
	failing := r.intakeMessage(message, metadata, decoded.Source, decoded.EventID)
	var givenUp, givingUp, dropped bool
	err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		failure, err := record.NewStore().NoteRedelivery(ctx, tx, failing, int(delivered), now)
		if err != nil {
			return err
		}
		switch {
		case failure.GivenUp():
			givenUp = true
		case uint64(failure.EndedDelivery) < delivered-1 && giveUpDue(delivered-1, failure.FirstFailedAt, now, spec):
			held := false
			if uint64(failure.EndedDelivery)+2 >= delivered {
				if held, err = record.IntakeHeldReviewWithinBound(ctx, tx, failure.ID, now.Add(-keptFactsBound(r.maxAge))); err != nil {
					return err
				}
			}
			if !held {
				givingUp = true
				owner, unowned, err := ownerOfFailedEvent(ctx, tx, failing, decoded)
				if err != nil {
					return err
				}
				if unowned {
					dropped = true
					return r.clearDropped(ctx, tx, metadata)
				}
				return r.giveUpOpen(ctx, tx, metadata, failure.ID, owner, record.GiveUpDidNotEnd, didNotEndError(delivered-1, failure.LastError), now)
			}
		}
		return nil
	})
	switch {
	case givenUp:
		return true, termMessage(spec.Logger, message)
	case givingUp && err != nil:
		nakResolve(spec, message, delivered, decoded.EventID, nakOutcome("give up a message whose delivery did not end",
			"nak the message whose give-up was not recorded", err))
		return true, false
	case dropped:
		r.logDropped(message, metadata, decoded.EventID, didNotEndError(delivered-1, ""))
		return true, termMessage(spec.Logger, message)
	case givingUp:
		return true, termMessage(spec.Logger, message)
	case err != nil:
		r.noteFailed(message, decoded, "note a redelivery", err)
	}
	return false, false
}

func (r consumerRun) failed(ctx context.Context, message jetstream.Msg, metadata *jetstream.MsgMetadata, decoded decodedMessage, outcome messageOutcome) bool {
	spec := r.spec
	delivered := deliveredCount(metadata)
	if metadata == nil {
		nakResolve(spec, message, delivered, decoded.EventID, outcome)
		return false
	}
	now := spec.Clock.Now()
	wait, _ := retryDelay(delivered, spec, outcome.err)
	retention := retentionEnds(metadata.Timestamp, now.Add(wait), r.maxAge, spec.RetentionMargin)
	stopping := ctx.Err() != nil
	var held *KeptReviewHold
	errors.As(outcome.err, &held)
	if stopping {
		if !retention && (held == nil || !held.readFailed()) {
			nakResolve(spec, message, delivered, decoded.EventID, outcome)
			return false
		}
		detached, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopGiveUpBound)
		defer cancel()
		ctx = detached
	}
	ctx = pg.Worker(ctx, pg.ClassSupervise)
	terminate, err := r.recordFailure(ctx, message, metadata, decoded, outcome, held, now, retention, stopping)
	if err != nil {
		r.noteFailed(message, decoded, "record a failed delivery", err)
	}
	if terminate {
		return termMessage(spec.Logger, message)
	}
	nakResolve(spec, message, delivered, decoded.EventID, outcome)
	return false
}

func (r consumerRun) recordFailure(ctx context.Context, message jetstream.Msg, metadata *jetstream.MsgMetadata, decoded decodedMessage,
	outcome messageOutcome, held *KeptReviewHold, now time.Time, retention, stopping bool) (bool, error) {
	spec := r.spec
	delivered := metadata.NumDelivered
	lastError := outcome.err.Error()
	failing := r.intakeMessage(message, metadata, decoded.Source, decoded.EventID)
	heldBack := held != nil || waitsForRecording(outcome.err)
	readFailed := held != nil && held.readFailed()
	mayDrop := outcome.applying != nil && !heldBack && !mayEnterWorkflow(outcome.applying)
	var givenUp, givingUp, dropped bool
	err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var owner failedEventOwner
		if mayDrop || retention {
			var namesNoLegionIssue bool
			var err error
			owner, namesNoLegionIssue, err = ownerOfFailedEvent(ctx, tx, failing, decoded)
			if err != nil {
				return err
			}
			if namesNoLegionIssue {
				dropped = true
				return r.clearDropped(ctx, tx, metadata)
			}
		}
		if readFailed {
			if err := record.LockHeldReview(ctx, tx, held.rowID, spec.Project); err != nil {
				return err
			}
		}
		failure, err := record.NewStore().NoteFailure(ctx, tx, failing, int(delivered), lastError, now)
		if err != nil {
			return err
		}
		if readFailed {
			if err := record.SetIntakeHeldReview(ctx, tx, failure.ID, held.rowID, spec.Project); err != nil {
				return err
			}
		}
		var reason record.IntakeGiveUpReason
		switch {
		case failure.GivenUp():
			givenUp = true
			return nil
		case !stopping && !heldBack && giveUpDue(delivered, failure.FirstFailedAt, now, spec):
			reason = record.GiveUpBound
		case retention:
			reason = record.GiveUpRetention
		default:
			return nil
		}
		givingUp = true
		if !mayDrop && !retention {
			var unowned bool
			if owner, unowned, err = ownerOfFailedEvent(ctx, tx, failing, decoded); err != nil {
				return err
			}
			if unowned {
				_, err := record.NewStore().ClearIntakeFailure(ctx, tx, failing.Project, failing.Consumer, failing.StreamSeq, failing.StoredAt)
				dropped = true
				return err
			}
		}
		return r.giveUpOpen(ctx, tx, metadata, failure.ID, owner, reason, lastError, now)
	})
	switch {
	case givenUp:
		return true, nil
	case err == nil && dropped:
		r.logDropped(message, metadata, decoded.EventID, lastError)
		return true, nil
	case err == nil:
		return givingUp, nil
	case givingUp && !stopping:
		return false, errors.Join(err, r.noteFailureAlone(ctx, failing, int(delivered), lastError, now))
	}
	return false, err
}

func (r consumerRun) noteFailureAlone(ctx context.Context, failing record.IntakeMessage, delivered int, lastError string, now time.Time) error {
	return store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := record.NewStore().NoteFailure(ctx, tx, failing, delivered, lastError, now)
		return err
	})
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

func (r consumerRun) noteFailed(message jetstream.Msg, decoded decodedMessage, step string, err error) {
	logMessage(r.spec.Logger, slog.LevelWarn, "intake: the give-up record of a delivery was not written; the delivery goes on without it", message,
		"step", step, "event_id", decoded.EventID, "error", err)
}

func (r consumerRun) recordGiveUp(ctx context.Context, tx pgx.Tx, metadata *jetstream.MsgMetadata, given record.IntakeFailure, owner failedEventOwner, now time.Time, whole string) error {
	if err := r.position(metadata, false).record(ctx, tx); err != nil {
		return err
	}
	if err := queueGivenUpNotice(ctx, tx, given, owner, now, r.spec.EnqueueGivenUpNotice); err != nil {
		return err
	}
	wakeOnGiveUps(ctx, r.spec, []record.IntakeFailure{given})
	delivered := deliveredCount(metadata)
	pg.OnCommit(ctx, func() { logGiveUp(r.spec.Logger, given, delivered, whole) })
	return nil
}

func wakeOnGiveUps(ctx context.Context, spec ConsumerSpec, given []record.IntakeFailure) {
	if spec.DispatchGivenUp == nil {
		return
	}
	dispatch := dispatchConsumerName(spec.Project)
	var issues []string
	for _, failure := range given {
		issue, _, ok := subjectforms.IssueEventKey(failure.Subject)
		if ok && failure.Consumer == dispatch && !slices.Contains(issues, issue) {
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

func termMessage(logger *slog.Logger, message jetstream.Msg) bool {
	if err := message.Term(); err != nil {
		logMessage(logger, slog.LevelError, "intake: a given-up message was not terminated; it comes back and is terminated then", message, "error", err)
		return false
	}
	return true
}

func deliveredCount(metadata *jetstream.MsgMetadata) uint64 {
	if metadata == nil {
		return 0
	}
	return metadata.NumDelivered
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
	project := c.spec.Project
	return &failureSweep{spec: c.spec, pool: c.pool, info: c.consumerInfo,
		names: []string{dispatchConsumerName(project), githubConsumerName(project), WakeConsumerName(project)}}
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
		kept := given[:0]
		for _, failure := range given {
			owner, unowned, err := ownerOfFailedEvent(ctx, tx, failure.IntakeMessage, decodedMessage{})
			if err != nil {
				return err
			}
			if unowned {
				if err := record.NewStore().DiscardSweptIntakeFailure(ctx, tx, failure); err != nil {
					return err
				}
				pg.OnCommit(ctx, func() {
					spec.Logger.Warn(droppedEventLine, "project", failure.Project, "consumer", failure.Consumer,
						"subject", failure.Subject, "stream_seq", failure.StreamSeq, "event_id", failure.EventID, "ack_floor", floor)
				})
				continue
			}
			kept = append(kept, failure)
			if err := queueGivenUpNotice(ctx, tx, failure, owner, now, spec.EnqueueGivenUpNotice); err != nil {
				return err
			}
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
