package conversationkit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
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

var hiddenAnswerSQL = `(reply_id is not null and ` + access.ViewerFlag(core.AttemptVisibility, "private") + ` and not exists (
			select 1 from messages answer where answer.id = reply_id and ` + access.MessageClause("answer", core.AttemptVisibility) + `))`

var hiddenReasonSQL = `(error_author->>'kind' is not distinct from 'session' and ` + access.ViewerFlag(core.AttemptVisibility, "private") + `
			and not ` + access.SessionClause(`error_author->>'id'`, core.AttemptVisibility) + ` and exists (
			select 1 from messages failed where failed.id = message_id and failed.issue_key is null))`

// AttemptSight is what a caller may not read of an attempt: what became of it (access.AttemptClause), and the answer to it or the
// reason of its failure, which another agent than the one that they wrote to can have given in its place. What an agent says of a
// message on an issue goes by the issue. The reason goes by who gave it also once an answer took it out of the attempt, since an
// attempt that was read or kept before still holds it.
type AttemptSight struct {
	Withheld, answerHidden, reasonHidden bool
	reader                               []byte
}

var attemptSightSQL = `message_id in (select id from withheld), ` + hiddenAnswerSQL + `, ` + hiddenReasonSQL + `, ` + core.AttemptVisibility

// Columns is where the columns of attemptSightSQL go.
func (sight *AttemptSight) Columns() []any {
	return []any{&sight.Withheld, &sight.answerHidden, &sight.reasonHidden, &sight.reader}
}

// KeepReader keeps what the statement of this sight resolved of the caller for the rest of the request (access.KeepArgument).
func (sight AttemptSight) KeepReader(ctx context.Context) error {
	return access.KeepArgument(ctx, sight.reader)
}

// Shown is the attempt as its caller may read it. One who may not read what became of the attempts gets the first as it was committed
// (attemptAsCommitted), and no other: that there is a second tells that something became of the first.
func (sight AttemptSight) Shown(attempt model.MessageDelivery) (model.MessageDelivery, bool) {
	if sight.Withheld {
		return attemptAsCommitted(attempt), attempt.Attempt == 1
	}
	if sight.answerHidden {
		attempt.ReplyID = nil
	}
	if sight.reasonHidden && attempt.Error != nil {
		reason := contracts.HiddenDeliveryCause
		attempt.Error = &reason
	}
	return attempt, true
}

// Kept is the stored answer of an attempt whose caller may read what became of it, without what this sight hides.
func (sight AttemptSight) Kept(stored []byte) ([]byte, error) {
	if !sight.answerHidden && !sight.reasonHidden {
		return stored, nil
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(stored, &members); err != nil {
		return nil, fmt.Errorf("decode a kept attempt: %w", err)
	}
	hide := func(hidden bool, member string, shape any) (err error) {
		if raw := members[member]; hidden && raw != nil && string(raw) != "null" {
			members[member], err = json.Marshal(shape)
		}
		return err
	}
	if err := errors.Join(hide(sight.answerHidden, "reply_id", nil), hide(sight.reasonHidden, "error", contracts.HiddenDeliveryCause)); err != nil {
		return nil, err
	}
	return contracts.EncodeInStoredOrder(stored, members)
}

// SightOfAttempt reads what the caller may not read of one attempt.
func SightOfAttempt(ctx context.Context, q core.Queryer, messageID string, attempt int) (AttemptSight, error) {
	if _, _, admitted := core.AdmittedCallerIn(ctx); !admitted || core.CallerSeesEveryRow(ctx) {
		return AttemptSight{}, nil
	}
	defer core.AuthTimeOf(ctx).Span()()
	credential, err := core.CredentialArgumentIn(ctx)
	if err != nil {
		return AttemptSight{}, err
	}
	var sight AttemptSight
	if err := q.QueryRow(ctx, core.WithheldAttemptsSQL+`
		select `+attemptSightSQL+` from message_deliveries where message_id = any($1::uuid[]) and attempt = $3
	`, []string{messageID}, credential, attempt).Scan(sight.Columns()...); err != nil {
		return AttemptSight{}, err
	}
	return sight, sight.KeepReader(ctx)
}

// LoadReadersAttempt is LoadMessageDeliveryAttempt for an answer to the caller (AttemptSight).
func LoadReadersAttempt(ctx context.Context, q core.Queryer, messageID string, attempt int) (model.MessageDelivery, error) {
	read, err := LoadMessageDeliveryAttempt(ctx, q, messageID, attempt)
	if err != nil {
		return model.MessageDelivery{}, err
	}
	sight, err := SightOfAttempt(ctx, q, messageID, attempt)
	if err != nil {
		return model.MessageDelivery{}, err
	}
	shown, held := sight.Shown(read)
	if !held {
		return model.MessageDelivery{}, pgx.ErrNoRows
	}
	return shown, nil
}

var MessageDeliveriesQuery = core.WithheldAttemptsSQL + `
		select ` + MessageDeliveryColumns + `, ` + attemptSightSQL + `
		from message_deliveries where message_id = any($1::uuid[]) order by message_id, attempt
	`

// attemptAsCommitted is what the writer of a message knew of its first attempt when the message was stored. It tells nothing of the
// agent that it went to, not even whether there is one.
func attemptAsCommitted(first model.MessageDelivery) model.MessageDelivery {
	return model.MessageDelivery{
		MessageID: first.MessageID, Attempt: first.Attempt, Delivery: first.Delivery, State: model.DeliveryStatePending,
		CreatedAt: first.CreatedAt, RequestedBy: first.RequestedBy,
	}
}

// LoadStoredMessageDeliveries reads every attempt of a message as it is stored, for a write that settles them: what its caller may
// read of an attempt does not decide what the write has to end.
func LoadStoredMessageDeliveries(ctx context.Context, q core.Queryer, messageID string) ([]model.MessageDelivery, error) {
	rows, err := q.Query(ctx, `select `+MessageDeliveryColumns+` from message_deliveries where message_id = $1 order by attempt`, messageID)
	if err != nil {
		return nil, err
	}
	attempts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.MessageDelivery, error) { return ScanMessageDelivery(row) })
	if err != nil {
		return nil, err
	}
	return attempts, LoadMessageAttemptTimes(ctx, q, AppendFailedMessageAttempts(nil, attempts))
}
