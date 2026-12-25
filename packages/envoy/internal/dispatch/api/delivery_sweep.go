package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

const deliverySweepBatch = 100

const deliverySweepWorkers = 4

func (s *server) sweepBatchSize() int { return cmp.Or(s.sweepBatch, deliverySweepBatch) }

const (
	undeliverableDocumentGone = "not sent: the document is gone"
	undeliverableMentionGone  = "not sent: the comment no longer mentions this target"
)

var (
	owedCommentAttempt       = `d.state = 'pending' and ` + model.OwedMentionAttemptSQL("d")
	supersededCommentAttempt = `d.state = 'pending' and ` + model.DeliveryClaimFreeSQL +
		` and ` + model.MentionAttemptDeliveredLaterSQL("d")
	commentAttemptMentionGone = `not exists (
		select 1 from comment_mentions cm where cm.comment_id = d.comment_id and cm.target = d.target
	)`
	commentAttemptDocumentGone = `not exists (
		select 1 from comments c
		where c.id = d.comment_id and (
			c.issue_key is not null
			or exists (select 1 from artifacts a where a.id = c.artifact_id and a.issue_key is null)
		)
	)`
)

func (s *server) settleOwedDeliveries(ctx context.Context) error {
	if sweepStopped(ctx) {
		return nil
	}
	if s.deps.Envoy == nil {
		s.resumeStoppedDefinitions(ctx)
		return nil
	}
	s.detached.Begin(1)
	defer s.detached.Done()
	if err := s.settleLapsedSideQuestions(ctx); err != nil {
		return sweepPassError(ctx, err)
	}
	owed, err := s.owedSideQuestions(ctx)
	if err != nil {
		return sweepPassError(ctx, err)
	}
	if len(owed) == 0 {
		s.sendOwedMessagesInstead(ctx)
	}
	sent := s.sendOwedSideQuestions(ctx, owed)
	s.resumeStoppedDefinitions(ctx)
	err = s.settleUnsendableMentions(ctx)
	sent()
	return err
}

func (s *server) sendOwedMessagesInstead(ctx context.Context) {
	rows, err := s.deps.Store.Pool.Query(ctx, `select message_id::text, coalesce(session_id, '') from message_deliveries
		where state = 'pending' and attempt = 1 limit 100`)
	if err != nil {
		return
	}
	owed, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ ID, Session string }])
	if err != nil {
		return
	}
	for _, attempt := range owed {
		if sweepStopped(ctx) {
			return
		}
		if s.sendSystemFrame(ctx, systemFrame{id: attempt.ID, body: "owed", writer: attempt.Session, key: attempt.ID + ":steer", mode: "steer"}) != nil {
			continue
		}
		message, err := s.loadMessage(ctx, s.deps.Store.Pool, "", attempt.ID)
		if err != nil {
			continue
		}
		tx, err := s.begin(ctx)
		if err != nil {
			continue
		}
		err = s.deps.Events.LockOwners(ctx, tx, messageDeliveryReceipt(message, message.Author, model.MessageDelivery{}, ""))
		var row model.MessageDelivery
		if err == nil {
			row, err = scanMessageDelivery(tx.QueryRow(ctx, `update message_deliveries set state = 'sent'
				where message_id = $1 and attempt = 1 and state = 'pending' returning `+messageDeliveryColumns, attempt.ID))
		}
		if err == nil {
			_, err = s.appendEvent(ctx, tx, messageDeliveryReceipt(message, message.Author, row, ""))
		}
		if err == nil {
			err = tx.Commit(ctx)
		}
		if err != nil {
			slog.Error("dispatch: send an owed message instead of the relay", "message", attempt.ID, "error", err)
		}
		_ = tx.Rollback(ctx)
	}
}

func (s *server) settleUnsendableMentions(ctx context.Context) error {
	if err := s.settleUndeliverable(ctx); err != nil {
		return sweepPassError(ctx, err)
	}
	return sweepPassError(ctx, s.settleSupersededMentions(ctx))
}

func (s *server) sendOwedSideQuestions(ctx context.Context, owed []string) (wait func()) {
	if len(owed) == 0 || sweepStopped(ctx) {
		return func() {}
	}
	slog.Info("dispatch: resume side questions a process left owed", "questions", len(owed))
	sending := context.WithoutCancel(ctx)
	if sweepCutoffFrom(ctx).clock != nil {
		sending = context.WithValue(sending, sweepCutoffKey{}, sweepCutoff{})
	}
	workers := min(deliverySweepWorkers, len(owed))
	pending := make(chan string, workers)
	ready := make(chan struct{}, workers)
	var sends sync.WaitGroup
	for range workers {
		ready <- struct{}{}
		sends.Go(func() {
			for definitionID := range pending {
				if !sweepStopped(ctx) {
					worker, err := poolguard.ForConcurrentRead(sending)
					if err == nil {
						err = s.resumeSideQuestion(worker, definitionID)
					}
					if err != nil {
						slog.Error("dispatch: resume an owed side question", "definition", definitionID, "error", err)
					}
				}
				ready <- struct{}{}
			}
		})
	}
	sends.Go(func() {
		defer close(pending)
		for _, definitionID := range owed {
			if sweepStopped(ctx) {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-ready:
			}
			if sweepStopped(ctx) {
				return
			}
			pending <- definitionID
		}
	})
	return sends.Wait
}

func (s *server) owedSideQuestions(ctx context.Context) ([]string, error) {
	if sweepStopped(ctx) {
		return nil, nil
	}
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select id::text from definitions
		where agent_answer is null and `+sideQuestionClaimable+`
		  and created_at < now() - $1::interval and created_at + $2::interval > now()
		order by created_at
		limit $4
	`, intervalOf(dispatchenvoy.CallWindow), intervalOf(sideQuestionWait), intervalOf(sideQuestionClaimBound), s.sweepBatchSize())
	if err != nil {
		return nil, fmt.Errorf("read the owed side questions: %w", err)
	}
	questions, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the owed side questions: %w", err)
	}
	return questions, nil
}

type undeliverableAttempt struct {
	attempt   int
	commentID string
	target    string
	cause     string
}

func (s *server) settleUndeliverable(ctx context.Context) error {
	total := 0
	defer func() {
		if total > 0 {
			slog.Info("dispatch: settled owed deliveries nothing can send", "attempts", total)
		}
	}()
	for !sweepStopped(ctx) {
		undeliverable, full, err := s.undeliverableDeliveries(ctx)
		if err != nil {
			return err
		}
		settled := 0
		for _, attempt := range undeliverable {
			if sweepStopped(ctx) {
				break
			}
			done, err := s.settleUndeliverableMention(ctx, attempt)
			if err != nil {
				if settlementBoundHit(ctx, err) {
					total += settled
					return errSweepCutoff
				}
				slog.Error("dispatch: settle an owed delivery nothing can send", "comment", attempt.commentID,
					"target", attempt.target, "attempt", attempt.attempt, "error", err)
				continue
			}
			if done {
				settled++
			}
		}
		total += settled
		if !full || settled == 0 {
			break
		}
	}
	return nil
}

func (s *server) settleSupersededMentions(ctx context.Context) error {
	total := 0
	defer func() {
		if total > 0 {
			slog.Info("dispatch: settled comment mention attempts a later attempt superseded", "attempts", total)
		}
	}()
	for !sweepStopped(ctx) {
		rows, err := s.deps.Store.Pool.Query(ctx, `
			select `+inboxsql.CommentDeliveryColumns+`
			from comment_deliveries d
			where `+supersededCommentAttempt+`
			order by d.created_at
			limit $1
		`, s.sweepBatchSize())
		if err != nil {
			return fmt.Errorf("read the superseded comment mention attempts: %w", err)
		}
		overtaken, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.CommentDelivery, error) {
			return scanCommentDelivery(row)
		})
		if err != nil {
			return fmt.Errorf("read the superseded comment mention attempts: %w", err)
		}
		settled := 0
		for _, attempt := range overtaken {
			if sweepStopped(ctx) {
				break
			}
			done, err := s.settleSupersededMention(ctx, attempt)
			if err != nil {
				if settlementBoundHit(ctx, err) {
					total += settled
					return errSweepCutoff
				}
				slog.Error("dispatch: settle a comment mention attempt a later attempt superseded",
					"comment", attempt.CommentID, "target", attempt.Target, "attempt", attempt.Attempt, "error", err)
				continue
			}
			if done {
				settled++
			}
		}
		total += settled
		if len(overtaken) < s.sweepBatchSize() || settled == 0 {
			break
		}
	}
	return nil
}

func (s *server) settleSupersededMention(ctx context.Context, attempt model.CommentDelivery) (bool, error) {
	if sweepStopped(ctx) {
		return false, errSweepCutoff
	}
	comment, err := s.loadComment(ctx, s.deps.Store.Pool, attempt.CommentID)
	if err != nil {
		return false, err
	}
	settled, err := s.supersedeCommentDelivery(
		ctx, comment, attempt, comment.Author, attemptClaim{attempt: attempt.Attempt})
	if err != nil {
		return false, err
	}
	return settled.State != "pending", nil
}

const lapsedSideQuestion = sideQuestionClaimable + ` and (agent_answer is not null or created_at + $1::interval <= now())`

func (s *server) settleLapsedSideQuestions(ctx context.Context) error {
	var total int64
	defer func() {
		if total > 0 {
			slog.Info("dispatch: settled side questions whose wait ended or that an answer reached", "definitions", total)
		}
	}()
	for !sweepStopped(ctx) {
		settled, err := s.deps.Store.Pool.Exec(ctx, `
			update definitions set `+settleUnsentSideQuestionSet+`
			where `+lapsedSideQuestion+` and id in (
				select id from definitions
				where `+lapsedSideQuestion+`
				order by created_at
				limit $2
			)`, intervalOf(sideQuestionWait), s.sweepBatchSize(), intervalOf(sideQuestionClaimBound))
		if err != nil {
			return fmt.Errorf("settle the side questions nothing sends any more: %w", err)
		}
		total += settled.RowsAffected()
		if settled.RowsAffected() < int64(s.sweepBatchSize()) {
			break
		}
	}
	return nil
}

func (s *server) undeliverableDeliveries(ctx context.Context) ([]undeliverableAttempt, bool, error) {
	if sweepStopped(ctx) {
		return nil, false, nil
	}
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select d.comment_id::text, d.target, d.attempt, `+commentAttemptMentionGone+`
		from comment_deliveries d
		where `+owedCommentAttempt+`
		  and (`+commentAttemptMentionGone+` or `+commentAttemptDocumentGone+`)
		order by d.created_at
		limit $1
	`, s.sweepBatchSize())
	if err != nil {
		return nil, false, fmt.Errorf("read the undeliverable comment mention attempts: %w", err)
	}
	mentions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (undeliverableAttempt, error) {
		var attempt undeliverableAttempt
		var gone bool
		if err := row.Scan(&attempt.commentID, &attempt.target, &attempt.attempt, &gone); err != nil {
			return undeliverableAttempt{}, err
		}
		attempt.cause = undeliverableDocumentGone
		if gone {
			attempt.cause = undeliverableMentionGone
		}
		return attempt, nil
	})
	if err != nil {
		return nil, false, fmt.Errorf("read the undeliverable comment mention attempts: %w", err)
	}
	return mentions, len(mentions) == s.sweepBatchSize(), nil
}

func (s *server) settleUndeliverableMention(ctx context.Context, undeliverable undeliverableAttempt) (bool, error) {
	if sweepStopped(ctx) {
		return false, errSweepCutoff
	}
	comment, err := s.loadComment(ctx, s.deps.Store.Pool, undeliverable.commentID)
	if err != nil {
		return false, err
	}
	tx, err := s.beginDeliverySettlement(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	if err := s.deps.Events.LockOwners(ctx, tx, commentDeliveryReceipt(comment, comment.Author,
		model.CommentDelivery{Target: undeliverable.target, Attempt: undeliverable.attempt})); err != nil {
		return false, err
	}
	failed, err := scanCommentDelivery(tx.QueryRow(ctx, `
		update comment_deliveries d set state = 'failed', error = $4, claimed_at = now()
		where d.comment_id = $1 and d.target = $2 and d.attempt = $3 and d.state = 'pending' and `+model.DeliveryClaimFreeSQL+`
		  and (`+commentAttemptMentionGone+` or `+commentAttemptDocumentGone+`)
		returning `+inboxsql.CommentDeliveryColumns,
		comment.ID, undeliverable.target, undeliverable.attempt, undeliverable.cause))
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	receipt, err := s.appendEvent(ctx, tx, commentDeliveryReceipt(comment, comment.Author, failed))
	if err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	s.publish(ctx, receipt)
	return true, nil
}

func (s *server) beginDeliverySettlement(ctx context.Context) (pgx.Tx, error) {
	cutoff := sweepCutoffFrom(ctx)
	if cutoff.clock == nil {
		return s.begin(ctx)
	}
	if sweepStopped(ctx) {
		return nil, errSweepCutoff
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return nil, err
	}
	return &settlementTx{Tx: tx, cutoff: cutoff}, nil
}

func settlementBoundHit(ctx context.Context, err error) bool {
	if sweepCutoffFrom(ctx).clock == nil {
		return false
	}
	if sweepPassError(ctx, err) == nil {
		return true
	}
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.Code == "55P03" || pgErr.Code == "57014") && sweepStopped(ctx)
}

type settlementTx struct {
	pgx.Tx
	cutoff sweepCutoff
}

func (t *settlementTx) before(ctx context.Context) error {
	left := t.cutoff.at.Sub(t.cutoff.clock.Now())
	if left <= 0 || ctx.Err() != nil {
		return errSweepCutoff
	}
	ms := strconv.FormatInt(store.AtLeastMilliseconds(left), 10)
	if _, err := t.Tx.Exec(ctx, `select set_config('lock_timeout', $1, true), set_config('statement_timeout', $1, true)`, ms); err != nil {
		return err
	}
	if !t.cutoff.clock.Now().Before(t.cutoff.at) || ctx.Err() != nil {
		return errSweepCutoff
	}
	return nil
}

func (t *settlementTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if err := t.before(ctx); err != nil {
		return pgconn.CommandTag{}, err
	}
	return t.Tx.Exec(ctx, sql, args...)
}

func (t *settlementTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if err := t.before(ctx); err != nil {
		return nil, err
	}
	return t.Tx.Query(ctx, sql, args...)
}

func (t *settlementTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if err := t.before(ctx); err != nil {
		return refusedRow{err: err}
	}
	return t.Tx.QueryRow(ctx, sql, args...)
}

func (t *settlementTx) Commit(ctx context.Context) error {
	if err := t.before(ctx); err != nil {
		return err
	}
	return t.Tx.Commit(ctx)
}

func (t *settlementTx) Rollback(context.Context) error {
	ctx, cancel := duty.LeaseCall()
	defer cancel()
	return t.Tx.Rollback(ctx)
}

func (t *settlementTx) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	return &settlementBatch{tx: t, ctx: ctx, pending: batch.QueuedQueries}
}

type settlementBatch struct {
	tx      *settlementTx
	ctx     context.Context
	pending []*pgx.QueuedQuery
	current pgx.BatchResults
	err     error
}

func (b *settlementBatch) finishCurrent() {
	if b.current != nil {
		b.err = b.current.Close()
		b.current = nil
	}
}

func (b *settlementBatch) next() (pgx.BatchResults, error) {
	b.finishCurrent()
	if b.err != nil {
		return nil, b.err
	}
	if len(b.pending) == 0 {
		return nil, pgx.ErrNoRows
	}
	if err := b.tx.before(b.ctx); err != nil {
		b.err = err
		return nil, err
	}
	b.current = b.tx.Tx.SendBatch(b.ctx, &pgx.Batch{QueuedQueries: b.pending[:1:1]})
	b.pending = b.pending[1:]
	return b.current, nil
}

func (b *settlementBatch) Exec() (pgconn.CommandTag, error) {
	part, err := b.next()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return part.Exec()
}

func (b *settlementBatch) Query() (pgx.Rows, error) {
	part, err := b.next()
	if err != nil {
		return nil, err
	}
	return part.Query()
}

func (b *settlementBatch) QueryRow() pgx.Row {
	part, err := b.next()
	if err != nil {
		return refusedRow{err: err}
	}
	return part.QueryRow()
}

func (b *settlementBatch) Close() error {
	b.finishCurrent()
	for b.err == nil && len(b.pending) != 0 {
		if _, err := b.next(); err != nil {
			return err
		}
		b.finishCurrent()
	}
	return b.err
}

func (*settlementBatch) Tx() pgx.Tx { return nil }
