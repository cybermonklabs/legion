package conversations

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/duty"

	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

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
			or c.direct_session_id is not null
			or exists (select 1 from artifacts a where a.id = c.artifact_id and a.issue_key is null)
		)
	)`
)

func (s *Server) SettleOwedDeliveries(ctx context.Context) error {
	if !s.Detached.Begin(1) {
		return nil
	}
	defer s.Detached.Done()
	if err := core.RunSweep(ctx, "saved report notices", func() error { return legionkit.Of(s.Server).SettleReportNotices(ctx) }); err != nil {
		return err
	}
	if s.Deps.Envoy == nil {
		s.resumeStoppedDefinitions(ctx)
		return nil
	}
	questions := &graph.Server{Server: s.Server}
	if err := core.RunSweep(ctx, "lapsed side questions", func() error { return questions.SettleLapsedSideQuestions(ctx) }); err != nil {
		return err
	}
	var owed []string
	if err := core.RunSweep(ctx, "owed side questions", func() (err error) {
		owed, err = questions.OwedSideQuestions(ctx)
		return err
	}); err != nil {
		return err
	}
	sent := questions.SendOwedSideQuestions(ctx, owed)
	s.resumeStoppedDefinitions(ctx)
	err := errors.Join(s.settleUnsendableMentions(ctx), s.settleOpenWriteReceipts(ctx))
	return errors.Join(err, core.SweepFailure(ctx, "owed side questions", sent()))
}

func (s *Server) settleUnsendableMentions(ctx context.Context) error {
	ctx = store.WithBackgroundPass(ctx)
	if err := core.RunSweep(ctx, "undeliverable mentions", func() error { return s.SettleUndeliverable(ctx) }); err != nil {
		return err
	}
	return core.RunSweep(ctx, "superseded mentions", func() error { return s.SettleSupersededMentions(ctx) })
}

func (s *Server) settleOpenWriteReceipts(ctx context.Context) error {
	ctx = store.WithBackgroundPass(ctx)
	return core.RunSweep(ctx, "write receipts of gone sessions", func() error { return s.settleCommentReceipts(ctx) })
}

type UndeliverableAttempt struct {
	attempt   int
	commentID string
	target    string
	cause     string
}

func (s *Server) SettleUndeliverable(ctx context.Context) error {
	total := 0
	defer func() {
		if total > 0 {
			slog.Info("dispatch: settled owed deliveries nothing can send", "attempts", total)
		}
	}()
	for {
		undeliverable, full, err := s.UndeliverableDeliveries(ctx)
		if err != nil {
			return err
		}
		settled := 0
		for _, attempt := range undeliverable {
			if core.SweepStopped(ctx) {
				total += settled
				return core.ErrSweepCutoff
			}
			done, err := s.SettleUndeliverableMention(ctx, attempt)
			if err != nil {
				if settlementBoundHit(ctx, err) {
					total += settled
					return core.ErrSweepCutoff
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
			return nil
		}
	}
}

func (s *Server) SettleSupersededMentions(ctx context.Context) error {
	total := 0
	defer func() {
		if total > 0 {
			slog.Info("dispatch: settled comment mention attempts a later attempt superseded", "attempts", total)
		}
	}()
	for {
		if core.SweepStopped(ctx) {
			return core.ErrSweepCutoff
		}
		rows, err := s.Deps.Store.Pool.Query(ctx, `
			select `+inboxsql.CommentDeliveryColumns+`
			from comment_deliveries d
			where `+supersededCommentAttempt+`
			order by d.created_at
			limit $1
		`, conversationkit.Of(s.Server).SweepBatchSize())
		if err != nil {
			return fmt.Errorf("read the superseded comment mention attempts: %w", err)
		}
		overtaken, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.CommentDelivery, error) {
			return conversationkit.ScanCommentDelivery(row)
		})
		if err != nil {
			return fmt.Errorf("read the superseded comment mention attempts: %w", err)
		}
		settled := 0
		for _, attempt := range overtaken {
			if core.SweepStopped(ctx) {
				total += settled
				return core.ErrSweepCutoff
			}
			done, err := s.settleSupersededMention(ctx, attempt)
			if err != nil {
				if settlementBoundHit(ctx, err) {
					total += settled
					return core.ErrSweepCutoff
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
		if len(overtaken) < conversationkit.Of(s.Server).SweepBatchSize() || settled == 0 {
			return nil
		}
	}
}

func (s *Server) settleSupersededMention(ctx context.Context, attempt model.CommentDelivery) (bool, error) {
	if core.SweepStopped(ctx) {
		return false, core.ErrSweepCutoff
	}
	comment, err := conversationkit.Of(s.Server).LoadComment(ctx, s.Deps.Store.Pool, attempt.CommentID)
	if err != nil {
		return false, err
	}
	settled, err := s.supersedeCommentDelivery(
		ctx, comment, attempt, comment.Author, AttemptClaim{attempt: attempt.Attempt})
	if err != nil {
		return false, err
	}
	return settled.State != "pending", nil
}

func (s *Server) UndeliverableDeliveries(ctx context.Context) ([]UndeliverableAttempt, bool, error) {
	if core.SweepStopped(ctx) {
		return nil, false, core.ErrSweepCutoff
	}
	rows, err := s.Deps.Store.Pool.Query(ctx, `
		select d.comment_id::text, d.target, d.attempt, `+commentAttemptMentionGone+`
		from comment_deliveries d
		where `+owedCommentAttempt+`
		  and (`+commentAttemptMentionGone+` or `+commentAttemptDocumentGone+`)
		order by d.created_at
		limit $1
	`, conversationkit.Of(s.Server).SweepBatchSize())
	if err != nil {
		return nil, false, fmt.Errorf("read the undeliverable comment mention attempts: %w", err)
	}
	mentions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (UndeliverableAttempt, error) {
		var attempt UndeliverableAttempt
		var gone bool
		if err := row.Scan(&attempt.commentID, &attempt.target, &attempt.attempt, &gone); err != nil {
			return UndeliverableAttempt{}, err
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
	return mentions, len(mentions) == conversationkit.Of(s.Server).SweepBatchSize(), nil
}

func (s *Server) SettleUndeliverableMention(ctx context.Context, undeliverable UndeliverableAttempt) (bool, error) {
	if core.SweepStopped(ctx) {
		return false, core.ErrSweepCutoff
	}
	comment, err := conversationkit.Of(s.Server).LoadComment(ctx, s.Deps.Store.Pool, undeliverable.commentID)
	if err != nil {
		return false, err
	}
	var settled bool
	var receipt model.Event
	err = s.runDeliverySettlement(ctx, comment.ID, commentDeliveryReceipt(comment, comment.Author,
		model.CommentDelivery{Target: undeliverable.target, Attempt: undeliverable.attempt},
	), func(ctx context.Context, tx pgx.Tx) error {
		failed, err := conversationkit.ScanCommentDelivery(tx.QueryRow(ctx, `
			update comment_deliveries d set state = 'failed', error = $4, claimed_at = now()
			where d.comment_id = $1 and d.target = $2 and d.attempt = $3 and d.state = 'pending' and `+model.DeliveryClaimFreeSQL+`
			  and (`+commentAttemptMentionGone+` or `+commentAttemptDocumentGone+`)
			returning `+inboxsql.CommentDeliveryColumns,
			comment.ID, undeliverable.target, undeliverable.attempt, undeliverable.cause))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		settled = true
		receipt, err = s.AppendEvent(ctx, tx, commentDeliveryReceipt(comment, comment.Author, failed))
		return err
	})
	if err != nil || !settled {
		return false, err
	}
	s.Publish(ctx, receipt)
	return true, nil
}

func (s *Server) runDeliverySettlement(
	ctx context.Context, commentID string, receipt model.Event, settle func(ctx context.Context, tx pgx.Tx) error,
) error {
	pool, err := s.ReadyPool()
	if err != nil {
		return err
	}
	cutoff := core.SweepCutoffFrom(ctx)
	if cutoff.Clock != nil && core.SweepStopped(ctx) {
		return core.ErrSweepCutoff
	}
	return pool.InBackground(ctx, store.BackgroundStep{
		Name: "delivery-sweep", Subject: commentID,
		Opening: func(ctx context.Context, tx pgx.Tx, _ int) error {
			return s.Deps.Events.LockOwners(ctx, tx, receipt)
		},
		Work: func(ctx context.Context, tx pgx.Tx) error {
			if cutoff.Clock != nil {
				tx = &settlementTx{Tx: tx, cutoff: cutoff}
			}
			defer tx.Rollback(ctx)
			if err := settle(ctx, tx); err != nil {
				return err
			}
			return tx.Commit(ctx)
		},
	})
}

func settlementBoundHit(ctx context.Context, err error) bool {
	if core.SweepCutoffFrom(ctx).Clock == nil {
		return false
	}
	if core.SweepPassError(ctx, err) == nil {
		return true
	}
	return store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable, pgerrcode.QueryCanceled) && core.SweepStopped(ctx)
}

type settlementTx struct {
	pgx.Tx
	cutoff    core.SweepCutoff
	lockBound time.Duration
}

func (t *settlementTx) Unwrapped() pgx.Tx { return t.Tx }

func (t *settlementTx) before(ctx context.Context) error {
	left := t.cutoff.At.Sub(t.cutoff.Clock.Now())
	if left <= 0 {
		return core.ErrSweepCutoff
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	ms := strconv.FormatInt(store.AtLeastMilliseconds(left), 10)
	lock := ms
	if t.lockBound > 0 && t.lockBound < left {
		lock = strconv.FormatInt(store.AtLeastMilliseconds(t.lockBound), 10)
	}
	if _, err := t.Tx.Exec(ctx, `select set_config('lock_timeout', $1, true), set_config('statement_timeout', $2, true)`,
		lock, ms); err != nil {
		return err
	}
	if !t.cutoff.Clock.Now().Before(t.cutoff.At) {
		return core.ErrSweepCutoff
	}
	return ctx.Err()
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
		return core.RefusedRow{Err: err}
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
		return core.RefusedRow{Err: err}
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
