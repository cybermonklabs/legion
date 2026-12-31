package conversationkit

import (
	"context"
	"encoding/json"

	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const MessageDeliveryColumns = `message_id::text, attempt, delivery, session_id, envelope_id, duplicate, state, error, reply_id::text, created_at, requested_by, accepted_at, accepted_as, withdrawn_at`

func ScanMessageDelivery(row pgx.Row, extra ...any) (model.MessageDelivery, error) {
	var delivery model.MessageDelivery
	var requestedBy []byte
	fields := []any{
		&delivery.MessageID, &delivery.Attempt, &delivery.Delivery, &delivery.SessionID, &delivery.EnvelopeID,
		&delivery.Duplicate, &delivery.State, &delivery.Error, &delivery.ReplyID, &delivery.CreatedAt,
		&requestedBy, &delivery.AcceptedAt, &delivery.AcceptedAs, &delivery.WithdrawnAt,
	}
	if err := row.Scan(append(fields, extra...)...); err != nil {
		return model.MessageDelivery{}, err
	}
	if requestedBy != nil {
		delivery.RequestedBy = &model.Actor{}
		if err := json.Unmarshal(requestedBy, delivery.RequestedBy); err != nil {
			return model.MessageDelivery{}, fmt.Errorf("decode delivery requester: %w", err)
		}
	}
	return delivery, nil
}

func LoadMessageDeliveryAttempt(ctx context.Context, q core.Queryer, messageID string, attempt int) (model.MessageDelivery, error) {
	read, err := ScanMessageDelivery(q.QueryRow(ctx, `
		select `+MessageDeliveryColumns+` from message_deliveries where message_id = $1 and attempt = $2
	`, messageID, attempt))
	if err != nil {
		return model.MessageDelivery{}, err
	}
	return TimedMessageAttempt(ctx, q, read)
}
