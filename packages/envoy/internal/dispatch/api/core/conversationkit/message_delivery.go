package conversationkit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

var ErrMessageMissing = core.Errorf(apicode.MessageNotFound, "message not found")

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

// LoadReadersAttempt is LoadMessageDeliveryAttempt for the admitted caller, and gives an attempt whose reply they may not read as an
// unanswered one. A write of Dispatch's own has no caller and gets the attempt whole.
func LoadReadersAttempt(ctx context.Context, q core.Queryer, messageID string, attempt int) (model.MessageDelivery, error) {
	read, err := LoadMessageDeliveryAttempt(ctx, q, messageID, attempt)
	if err != nil {
		return model.MessageDelivery{}, err
	}
	return WithoutUnreadReply(ctx, q, read)
}

func WithoutUnreadReply(ctx context.Context, q core.Queryer, attempt model.MessageDelivery) (model.MessageDelivery, error) {
	if _, _, admitted := core.AdmittedCallerIn(ctx); !admitted || attempt.ReplyID == nil {
		return attempt, nil
	}
	if viewer, held := core.ViewerFrom(ctx); held && access.SeesEveryRow(viewer) {
		return attempt, nil
	}
	err := core.RefuseUnreadDirectMessage(ctx, q, *attempt.ReplyID, ErrMessageMissing)
	if errors.Is(err, ErrMessageMissing) {
		attempt.ReplyID, err = nil, nil
	}
	return attempt, err
}

var MessageDeliveriesQuery = core.WithheldAttemptsSQL + `
		select ` + MessageDeliveryColumns + `, message_id in (select id from withheld),
		       reply_id is not null and ` + access.ViewerFlag(core.AttemptVisibility, "private") + ` and exists (
			select from messages reply where reply.id = message_deliveries.reply_id and not ` + access.MessageClause("reply", core.AttemptVisibility) + `
		       ), ` + core.AttemptVisibility + `
		from message_deliveries where message_id = any($1::uuid[]) order by message_id, attempt
	`
