package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const writeReceiptGrace = 5 * time.Minute

var writeReceiptSettleActor = model.Actor{Kind: "system", ID: "write-receipt-settle"}

type openWriteReceipt struct {
	messageID string
	attempt   int
	sessionID string
}

func (s *server) settleUnconfirmedReceipts(ctx context.Context) error {
	gone := map[string]bool{}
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
			sessionGone, asked := gone[receipt.sessionID]
			if !asked {
				sessionGone, err = s.sessionGone(ctx, receipt.sessionID)
				if err != nil {
					slog.Warn("dispatch: the listener could not say whether a session is gone; its write receipts wait",
						"session", receipt.sessionID, "error", err)
					return nil
				}
				gone[receipt.sessionID] = sessionGone
			}
			if !sessionGone {
				continue
			}
			settled, err := s.settleUnconfirmedReceipt(ctx, receipt)
			if err != nil {
				if settlementBoundHit(ctx, err) {
					return errSweepCutoff
				}
				slog.Error("dispatch: settle a write receipt of a gone session", "message", receipt.messageID,
					"attempt", receipt.attempt, "session", receipt.sessionID, "error", err)
				continue
			}
			if settled {
				total++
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
	var session, message *string
	attempt := 0
	if after != nil {
		session, message, attempt = &after.sessionID, &after.messageID, after.attempt
	}
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select message_id::text, attempt, session_id from message_deliveries
		where write_receipt = '`+model.WriteReceiptPending+`' and write_receipt_at < now() - $1::interval
		  and ($2::text is null or (session_id, message_id::text, attempt) > ($2::text, $3::text, $4::int))
		order by session_id, message_id::text, attempt
		limit $5
	`, intervalOf(writeReceiptGrace), session, message, attempt, s.sweepBatchSize())
	if err != nil {
		return nil, fmt.Errorf("read the open write receipts: %w", err)
	}
	open, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (openWriteReceipt, error) {
		var receipt openWriteReceipt
		err := row.Scan(&receipt.messageID, &receipt.attempt, &receipt.sessionID)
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

func (s *server) settleUnconfirmedReceipt(ctx context.Context, receipt openWriteReceipt) (bool, error) {
	if sweepStopped(ctx) {
		return false, errSweepCutoff
	}
	message, err := s.loadMessage(ctx, s.deps.Store.Pool, "", receipt.messageID)
	if err != nil {
		return false, err
	}
	tx, err := s.beginDeliverySettlement(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	if err := lockDeliveredMessage(ctx, tx, message.ID); err != nil {
		return false, err
	}
	settled, err := scanMessageDelivery(tx.QueryRow(ctx, `
		update message_deliveries set `+model.WriteReceiptStepSQL("'"+model.WriteReceiptUnconfirmed+"'")+`
		where message_id = $1 and attempt = $2 and write_receipt = '`+model.WriteReceiptPending+`'
		returning `+messageDeliveryColumns,
		message.ID, receipt.attempt))
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	appended, err := s.appendEvent(ctx, tx, messageEvent(message, "message.written", writeReceiptSettleActor, model.MessageWrittenEventPayload{
		MessageID: message.ID, Attempt: receipt.attempt, SessionID: settled.SessionID, Target: messageTarget(message.Target),
		WriteReceipt: model.WriteReceiptUnconfirmed, WriteReceiptAt: *settled.WriteReceiptAt,
	}))
	if err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	s.publish(ctx, appended)
	return true, nil
}
