package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const writeReceiptGrace = 5 * time.Minute

// WriteReceiptSettleLockWait bounds how long a settle of a write receipt waits while it holds or
// takes the post's lock. Each lock wait of the settle ends there, and so does the listener's
// answer the settle asks for again, with the post's lock held, when the gone answer the pass acted
// on is older than this: that ask is the cost of settling only on a fresh gone, and this cap is
// what bounds it. An answer that does not come inside it, or comes as an error, is not gone, and
// the promise stays pending.
const WriteReceiptSettleLockWait = 500 * time.Millisecond

var writeReceiptSettleActor = model.Actor{Kind: "system", ID: "write-receipt-settle"}

var errListenerUnanswered = errors.New("the listener did not say in time whether the session is gone")

type receiptSettle int

const (
	receiptLeft receiptSettle = iota
	receiptSettled
	receiptSessionRunning
)

type openWriteReceipt struct {
	commentID string
	target    string
	attempt   int
	sessionID string
}

func (s *server) settleCommentReceipts(ctx context.Context) error {
	alive := map[string]bool{}
	total := 0
	defer func() {
		if total > 0 {
			slog.Info("dispatch: write receipts of gone sessions left unconfirmed", "attempts", total)
		}
	}()
	var after *openWriteReceipt
	for !sweepStopped(ctx) {
		open, err := s.openWriteReceipts(ctx, after)
		if err != nil {
			return err
		}
		for _, receipt := range open {
			if sweepStopped(ctx) {
				return nil
			}
			if alive[receipt.sessionID] {
				continue
			}
			asked := s.clock().Now()
			sessionGone, err := s.sessionGone(ctx, receipt.sessionID)
			if err != nil {
				slog.Warn("dispatch: the listener could not say whether a session is gone; its write receipts wait",
					"session", receipt.sessionID, "error", err)
				return nil
			}
			if !sessionGone {
				alive[receipt.sessionID] = true
				continue
			}
			settled, err := s.settleCommentReceipt(ctx, receipt, asked)
			if err != nil {
				if settlementBoundHit(ctx, err) {
					return errSweepCutoff
				}
				if errors.Is(err, errListenerUnanswered) {
					slog.Warn("dispatch: the listener could not say whether a session is gone; its write receipts wait",
						"session", receipt.sessionID, "error", err)
					return nil
				}
				if store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
					slog.Warn("dispatch: a write receipt's post or attempt was locked past the settle's bound; it waits for the next pass",
						"comment", receipt.commentID, "target", receipt.target, "attempt", receipt.attempt, "session", receipt.sessionID)
					continue
				}
				slog.Error("dispatch: settle a write receipt of a gone session", "comment", receipt.commentID,
					"target", receipt.target, "attempt", receipt.attempt, "session", receipt.sessionID, "error", err)
				continue
			}
			switch settled {
			case receiptSettled:
				total++
			case receiptSessionRunning:
				alive[receipt.sessionID] = true
			}
		}
		if len(open) < s.sweepBatchSize() {
			return nil
		}
		after = &open[len(open)-1]
	}
	return nil
}

func (s *server) openWriteReceipts(ctx context.Context, after *openWriteReceipt) ([]openWriteReceipt, error) {
	var session, comment, target *string
	attempt := 0
	if after != nil {
		session, comment, target, attempt = &after.sessionID, &after.commentID, &after.target, after.attempt
	}
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select comment_id::text, target, attempt, session_id from comment_deliveries
		where write_receipt = '`+model.WriteReceiptPending+`' and write_receipt_at < now() - $1::interval
		  and ($2::text is null or (session_id, comment_id, target, attempt) > ($2::text, $3::uuid, $4::text, $5::int))
		order by session_id, comment_id, target, attempt
		limit $6
	`, intervalOf(writeReceiptGrace), session, comment, target, attempt, s.sweepBatchSize())
	if err != nil {
		return nil, fmt.Errorf("read the open write receipts: %w", err)
	}
	open, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (openWriteReceipt, error) {
		var receipt openWriteReceipt
		err := row.Scan(&receipt.commentID, &receipt.target, &receipt.attempt, &receipt.sessionID)
		return receipt, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the open write receipts: %w", err)
	}
	return open, nil
}

func (s *server) sessionGone(ctx context.Context, sessionID string) (bool, error) {
	session, err := s.deps.Envoy.Session(ctx, sessionID)
	if errors.Is(err, dispatchenvoy.ErrNotFound) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return session.State == dispatchenvoy.StateGone, nil
}

func (s *server) settleCommentReceipt(ctx context.Context, receipt openWriteReceipt, goneAsked time.Time) (receiptSettle, error) {
	if sweepStopped(ctx) {
		return receiptLeft, errSweepCutoff
	}
	comment, err := s.loadComment(ctx, s.deps.Store.Pool, receipt.commentID)
	if err != nil {
		return receiptLeft, err
	}
	tx, err := s.beginDeliverySettlement(ctx)
	if err != nil {
		return receiptLeft, err
	}
	defer tx.Rollback(ctx)
	if err := boundSettlementLocks(ctx, tx, WriteReceiptSettleLockWait); err != nil {
		return receiptLeft, err
	}
	if _, err := s.lockOwnerOfComment(ctx, tx, comment.ID); err != nil {
		return receiptLeft, err
	}
	if s.clock().Now().Sub(goneAsked) > WriteReceiptSettleLockWait {
		asking, cancel := s.clock().WithTimeout(ctx, WriteReceiptSettleLockWait)
		gone, err := s.sessionGone(asking, receipt.sessionID)
		cancel()
		if err != nil {
			return receiptLeft, fmt.Errorf("%w: %w", errListenerUnanswered, err)
		}
		if !gone {
			return receiptSessionRunning, nil
		}
	}
	settled, err := scanCommentDelivery(tx.QueryRow(ctx, `
		update comment_deliveries set `+model.WriteReceiptStepSQL("'"+model.WriteReceiptUnconfirmed+"'")+`
		where comment_id = $1 and target = $2 and attempt = $3 and write_receipt = '`+model.WriteReceiptPending+`'
		returning `+inboxsql.CommentDeliveryColumns,
		comment.ID, receipt.target, receipt.attempt))
	if errors.Is(err, pgx.ErrNoRows) {
		return receiptLeft, nil
	}
	if err != nil {
		return receiptLeft, err
	}
	appended, err := s.appendEvent(ctx, tx, commentOwner(comment).event("comment.written", writeReceiptSettleActor, model.CommentWrittenEventPayload{
		CommentID: comment.ID, Attempt: receipt.attempt, SessionID: deref(settled.SessionID), Target: settled.Target,
		DirectSessionID: deref(comment.DirectSessionID), WriteReceipt: model.WriteReceiptUnconfirmed, WriteReceiptAt: *settled.WriteReceiptAt,
	}))
	if err != nil {
		return receiptLeft, err
	}
	if err := tx.Commit(ctx); err != nil {
		return receiptLeft, err
	}
	s.publish(ctx, appended)
	return receiptSettled, nil
}
