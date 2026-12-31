package core

import (
	"context"
	"encoding/json"

	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var ErrMessageMissing = Errorf(apicode.MessageNotFound, "message not found")

type AcceptedDelivery struct {
	model.MessageDelivery
	Body string `json:"body"`
}

type ReplyRead struct {
	ShapedMessage `dispatch:"private"`
	Duplicate     bool `json:"duplicate,omitempty"`
}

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

func LoadMessageDeliveryAttempt(ctx context.Context, q Queryer, messageID string, attempt int) (model.MessageDelivery, error) {
	read, err := ScanMessageDelivery(q.QueryRow(ctx, `
		select `+MessageDeliveryColumns+` from message_deliveries where message_id = $1 and attempt = $2
	`, messageID, attempt))
	if err != nil {
		return model.MessageDelivery{}, err
	}
	return TimedMessageAttempt(ctx, q, read)
}

const attemptVisibility = `(select arg from attempt_visibility)`

var withheldAttemptsSQL = `
		with attempt_visibility as materialized (select ` + access.ResolveArgumentSQL("$2") + ` as arg),
		withheld as materialized (
			select m.id from messages m
			where m.id = any($1::uuid[]) and ` + access.ViewerFlag(attemptVisibility, "private") + ` and not ` + access.AttemptClause("m", attemptVisibility) + `
		)
	`

var messageDeliveriesQuery = withheldAttemptsSQL + `
		select ` + MessageDeliveryColumns + `, message_id in (select id from withheld)
		from message_deliveries where message_id = any($1::uuid[]) order by message_id, attempt
	`

// AttemptsWithheld tells whether the caller gets the attempts of the message id only as they were committed
// (access.AttemptClause).
func AttemptsWithheld(ctx context.Context, q Queryer, id string) (bool, error) {
	credential, err := replyReader(ctx)
	if err != nil {
		return false, err
	}
	var withheld bool
	err = q.QueryRow(ctx, withheldAttemptsSQL+`select exists (select 1 from withheld)`, []string{id}, credential).Scan(&withheld)
	return withheld, err
}

// AttemptsAsCommitted is what the writer of a message knew of its attempts when the message was stored. It tells nothing of the
// agent that it went to, not even whether there is one.
func AttemptsAsCommitted(deliveries []model.MessageDelivery) []model.MessageDelivery {
	if len(deliveries) == 0 {
		return deliveries
	}
	first := deliveries[0]
	return []model.MessageDelivery{{
		MessageID: first.MessageID, Attempt: first.Attempt, Delivery: first.Delivery, State: model.DeliveryStatePending,
		CreatedAt: first.CreatedAt, RequestedBy: first.RequestedBy,
	}}
}

// ProjectKeptAttempt is the kept answer of one more attempt. A caller who may not read what became of it (AttemptsWithheld) gets the
// attempt as it was committed, with no recipient, as their first answer would be now. An agent goes on reading the message that it
// wrote once the one that it wrote to is hidden, so its repeat reaches the answer that was kept before.
func ProjectKeptAttempt(ctx context.Context, q Queryer, stored []byte) ([]byte, error) {
	var attempt model.MessageDelivery
	if err := json.Unmarshal(stored, &attempt); err != nil {
		return nil, fmt.Errorf("decode a kept attempt: %w", err)
	}
	if withheld, err := AttemptsWithheld(ctx, q, attempt.MessageID); err != nil || !withheld {
		return stored, err
	}
	committed, err := json.Marshal(AttemptsAsCommitted([]model.MessageDelivery{attempt})[0])
	if err != nil {
		return nil, err
	}
	return json.Marshal(RecipientJSON{Body: committed, Recipients: &model.WriteRecipients{Items: []model.WriteRecipient{}, EventIDs: []int64{}}})
}

// LoadMessageDeliveries reads the attempts of each message. A caller who may not read what became of them (access.AttemptClause)
// gets them as they were committed.
func (s *Server) LoadMessageDeliveries(ctx context.Context, q Queryer, messageIDs []string) (map[string][]model.MessageDelivery, error) {
	deliveries := make(map[string][]model.MessageDelivery, len(messageIDs))
	for _, id := range messageIDs {
		deliveries[id] = []model.MessageDelivery{}
	}
	if len(messageIDs) == 0 {
		return deliveries, nil
	}
	credential, err := replyReader(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := q.Query(ctx, messageDeliveriesQuery, messageIDs, credential)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	withheld := map[string]bool{}
	for rows.Next() {
		var hidden bool
		delivery, err := ScanMessageDelivery(rows, &hidden)
		if err != nil {
			return nil, err
		}
		deliveries[delivery.MessageID] = append(deliveries[delivery.MessageID], delivery)
		withheld[delivery.MessageID] = hidden
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	for id, hidden := range withheld {
		if hidden {
			deliveries[id] = AttemptsAsCommitted(deliveries[id])
		}
	}
	var failed []FailedAttempt
	for _, attempts := range deliveries {
		failed = appendFailedMessageAttempts(failed, attempts)
	}
	if err := loadMessageAttemptTimes(ctx, q, failed); err != nil {
		return nil, err
	}
	return deliveries, nil
}

func (s *Server) HydrateWrittenMessage(ctx context.Context, q Queryer, message *model.Message) error {
	deliveries, err := s.LoadMessageDeliveries(ctx, q, []string{message.ID})
	if err != nil {
		return err
	}
	message.Deliveries = deliveries[message.ID]
	return nil
}
