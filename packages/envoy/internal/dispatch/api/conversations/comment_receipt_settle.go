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

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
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

func (s *Server) settleCommentReceipts(ctx context.Context) error {
	alive := map[string]bool{}
	total := 0
	defer func() {
		if total > 0 {
			slog.Info("dispatch: write receipts of gone sessions left unconfirmed", "attempts", total)
		}
	}()
	batch := conversationkit.Of(s.Server).SweepBatchSize()
	var after *conversationkit.OpenWriteReceipt
	for !core.SweepStopped(ctx) {
		open, err := conversationkit.OpenWriteReceipts(ctx, s.Deps.Store.Pool, after, writeReceiptGrace, batch)
		if err != nil {
			return err
		}
		for _, receipt := range open {
			if core.SweepStopped(ctx) {
				return core.ErrSweepCutoff
			}
			if alive[receipt.SessionID] {
				continue
			}
			asked := s.Clock().Now()
			sessionGone, err := s.sessionGone(ctx, receipt.SessionID)
			if err != nil {
				slog.Warn("dispatch: the listener could not say whether a session is gone; its write receipts wait",
					"session", receipt.SessionID, "error", err)
				return nil
			}
			if !sessionGone {
				alive[receipt.SessionID] = true
				continue
			}
			settled, err := s.settleCommentReceipt(ctx, receipt, asked)
			if err != nil {
				if settlementBoundHit(ctx, err) {
					return core.ErrSweepCutoff
				}
				if errors.Is(err, errListenerUnanswered) {
					slog.Warn("dispatch: the listener could not say whether a session is gone; its write receipts wait",
						"session", receipt.SessionID, "error", err)
					return nil
				}
				if store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
					slog.Warn("dispatch: a write receipt's post or attempt was locked past the settle's bound; it waits for the next pass",
						"comment", receipt.PostID, "target", receipt.Target, "attempt", receipt.Attempt, "session", receipt.SessionID)
					continue
				}
				slog.Error("dispatch: settle a write receipt of a gone session", "comment", receipt.PostID,
					"target", receipt.Target, "attempt", receipt.Attempt, "session", receipt.SessionID, "error", err)
				continue
			}
			switch settled {
			case receiptSettled:
				total++
			case receiptSessionRunning:
				alive[receipt.SessionID] = true
			}
		}
		if len(open) < batch {
			return nil
		}
		after = &open[len(open)-1]
	}
	return nil
}

func (s *Server) sessionGone(ctx context.Context, sessionID string) (bool, error) {
	session, err := s.Deps.Envoy.Session(ctx, sessionID)
	if errors.Is(err, dispatchenvoy.ErrNotFound) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return session.State == dispatchenvoy.StateGone, nil
}

func (s *Server) settleCommentReceipt(ctx context.Context, receipt conversationkit.OpenWriteReceipt, goneAsked time.Time) (receiptSettle, error) {
	if core.SweepStopped(ctx) {
		return receiptLeft, core.ErrSweepCutoff
	}
	comment, err := conversationkit.Of(s.Server).LoadComment(ctx, s.Deps.Store.Pool, receipt.PostID)
	if err != nil {
		return receiptLeft, err
	}
	settled := receiptLeft
	var appended []model.Event
	template := model.CommentWritten.New(core.CommentOwner(comment).Event(writeReceiptSettleActor), writeReceiptSettleActor,
		model.CommentWrittenEventPayload{CommentID: comment.ID, Attempt: receipt.Attempt, SessionID: receipt.SessionID,
			Target: receipt.Target, DirectSessionID: core.Deref(comment.DirectSessionID)})
	err = s.runDeliverySettlement(ctx, comment.ID, template, func(ctx context.Context, tx pgx.Tx) error {
		settled, appended = receiptLeft, nil
		if err := boundSettlementLocks(ctx, tx, WriteReceiptSettleLockWait); err != nil {
			return err
		}
		if !hasOwner(comment) {
			if err := core.LockDirectPost(ctx, tx, comment.ID); err != nil {
				return err
			}
		}
		if s.Clock().Now().Sub(goneAsked) > WriteReceiptSettleLockWait {
			asking, cancel := s.Clock().WithTimeout(ctx, WriteReceiptSettleLockWait)
			gone, err := s.sessionGone(asking, receipt.SessionID)
			cancel()
			if err != nil {
				return fmt.Errorf("%w: %w", errListenerUnanswered, err)
			}
			if !gone {
				settled = receiptSessionRunning
				return nil
			}
		}
		events, err := conversationkit.Of(s.Server).SettleWriteReceipt(ctx, tx, comment, receipt, writeReceiptSettleActor)
		if err != nil {
			return err
		}
		if len(events) > 0 {
			settled, appended = receiptSettled, events
		}
		return nil
	})
	if err != nil {
		return receiptLeft, err
	}
	s.Publish(ctx, appended...)
	return settled, nil
}

func boundSettlementLocks(ctx context.Context, tx pgx.Tx, bound time.Duration) error {
	if settlement, settles := tx.(*settlementTx); settles {
		settlement.lockBound = bound
		return nil
	}
	_, err := tx.Exec(ctx, `select set_config('lock_timeout', $1, true)`,
		strconv.FormatInt(store.AtLeastMilliseconds(bound), 10))
	return err
}
