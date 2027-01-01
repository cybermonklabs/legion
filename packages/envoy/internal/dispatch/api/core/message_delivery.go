package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"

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

// UntriedReplacedText and PossiblySentReplacedText are what Dispatch itself says of an attempt that a retry in another mode replaced.
const (
	UntriedReplacedText      = "not sent: replaced by a retry in another mode"
	PossiblySentReplacedText = "superseded by a retry in another mode; it may already have been delivered"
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

var hiddenAnswerSQL = `(reply_id is not null and ` + access.ViewerFlag(attemptVisibility, "private") + ` and not exists (
			select 1 from messages answer where answer.id = reply_id and ` + access.MessageClause("answer", attemptVisibility) + `))`

var hiddenReasonSQL = `(error_author->>'kind' is not distinct from 'session' and ` + access.ViewerFlag(attemptVisibility, "private") + `
			and not ` + access.SessionClause(`error_author->>'id'`, attemptVisibility) + ` and exists (
			select 1 from messages failed where failed.id = message_id and failed.issue_key is null))`

// attemptSight is what a caller may not read of an attempt: what became of it (access.AttemptClause), and the answer to it or the
// reason of its failure, which another agent than the one that they wrote to can have given in its place. What an agent says of a
// message on an issue goes by the issue. The reason goes by who gave it also once an answer took it out of the attempt, since an
// attempt that was read or kept before still holds it.
type attemptSight struct{ withheld, answerHidden, reasonHidden bool }

var attemptSightSQL = `message_id in (select id from withheld), ` + hiddenAnswerSQL + `, ` + hiddenReasonSQL

func (sight *attemptSight) columns() []any {
	return []any{&sight.withheld, &sight.answerHidden, &sight.reasonHidden}
}

// shown is the attempt as its caller may read it. One who may not read what became of the attempts gets the first as it was committed
// (attemptAsCommitted), and no other: that there is a second tells that something became of the first.
func (sight attemptSight) shown(attempt model.MessageDelivery) (model.MessageDelivery, bool) {
	if sight.withheld {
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

// kept is the stored answer of an attempt whose caller may read what became of it, without what this sight hides.
func (sight attemptSight) kept(stored []byte) ([]byte, error) {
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

func sightOfAttempt(ctx context.Context, q Queryer, messageID string, attempt int) (attemptSight, error) {
	if _, _, admitted := AdmittedCallerIn(ctx); !admitted || seesEveryRow(ctx) {
		return attemptSight{}, nil
	}
	defer AuthTimeOf(ctx).Span()()
	credential, err := CredentialArgumentIn(ctx)
	if err != nil {
		return attemptSight{}, err
	}
	var sight attemptSight
	err = q.QueryRow(ctx, withheldAttemptsSQL+`
		select `+attemptSightSQL+` from message_deliveries where message_id = any($1::uuid[]) and attempt = $3
	`, []string{messageID}, credential, attempt).Scan(sight.columns()...)
	return sight, err
}

// LoadReadersAttempt is LoadMessageDeliveryAttempt for an answer to the caller (attemptSight).
func LoadReadersAttempt(ctx context.Context, q Queryer, messageID string, attempt int) (model.MessageDelivery, error) {
	read, err := LoadMessageDeliveryAttempt(ctx, q, messageID, attempt)
	if err != nil {
		return model.MessageDelivery{}, err
	}
	sight, err := sightOfAttempt(ctx, q, messageID, attempt)
	if err != nil {
		return model.MessageDelivery{}, err
	}
	shown, held := sight.shown(read)
	if !held {
		return model.MessageDelivery{}, pgx.ErrNoRows
	}
	return shown, nil
}

var messageDeliveriesQuery = withheldAttemptsSQL + `
		select ` + MessageDeliveryColumns + `, ` + attemptSightSQL + `
		from message_deliveries where message_id = any($1::uuid[]) order by message_id, attempt
	`

func seesEveryRow(ctx context.Context) bool {
	viewer, read := ViewerFrom(ctx)
	return read && access.SeesEveryRow(viewer)
}

// AttemptsWithheld tells whether the caller gets the attempts of one of the messages ids only as they were committed
// (access.AttemptClause).
func AttemptsWithheld(ctx context.Context, q Queryer, ids ...string) (bool, error) {
	if seesEveryRow(ctx) {
		return false, nil
	}
	defer AuthTimeOf(ctx).Span()()
	credential, err := CredentialArgumentIn(ctx)
	if err != nil {
		return false, err
	}
	var withheld bool
	err = q.QueryRow(ctx, withheldAttemptsSQL+`select exists (select 1 from withheld)`, ids, credential).Scan(&withheld)
	return withheld, err
}

// attemptAsCommitted is what the writer of a message knew of its first attempt when the message was stored. It tells nothing of the
// agent that it went to, not even whether there is one.
func attemptAsCommitted(first model.MessageDelivery) model.MessageDelivery {
	return model.MessageDelivery{
		MessageID: first.MessageID, Attempt: first.Attempt, Delivery: first.Delivery, State: model.DeliveryStatePending,
		CreatedAt: first.CreatedAt, RequestedBy: first.RequestedBy,
	}
}

// ProjectKeptAttempt is the kept answer of one more attempt. A caller who may not read what became of it (AttemptsWithheld) gets
// what their first answer would be now: the message's first attempt as it was committed, with no recipient. An agent goes on reading
// the message that it wrote once the one that it wrote to is hidden, so its repeat reaches the answer that was kept before. What an
// attempt leaves out for its caller (attemptSight), its kept answer leaves out too.
func ProjectKeptAttempt(ctx context.Context, q Queryer, stored []byte) ([]byte, error) {
	var attempt model.MessageDelivery
	if err := json.Unmarshal(stored, &attempt); err != nil {
		return nil, fmt.Errorf("decode a kept attempt: %w", err)
	}
	sight, err := sightOfAttempt(ctx, q, attempt.MessageID, attempt.Attempt)
	if err != nil {
		return nil, err
	}
	if !sight.withheld {
		return sight.kept(stored)
	}
	first, err := LoadReadersAttempt(ctx, q, attempt.MessageID, 1)
	if err != nil {
		return nil, err
	}
	committed, err := json.Marshal(first)
	if err != nil {
		return nil, err
	}
	return json.Marshal(RecipientJSON{Body: committed, Recipients: &model.WriteRecipients{Items: []model.WriteRecipient{}, EventIDs: []int64{}}})
}

// LoadMessageDeliveries reads the attempts of each message as the caller may read them (attemptSight). At a past time an attempt has
// its mode and its requester only from the moment when something became of it, so a caller who may not read what became of it gets neither.
func (s *Server) LoadMessageDeliveries(ctx context.Context, q Queryer, messageIDs []string) (map[string][]model.MessageDelivery, error) {
	deliveries := make(map[string][]model.MessageDelivery, len(messageIDs))
	for _, id := range messageIDs {
		deliveries[id] = []model.MessageDelivery{}
	}
	if len(messageIDs) == 0 {
		return deliveries, nil
	}
	credential, err := CredentialArgumentIn(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := q.Query(ctx, messageDeliveriesQuery, messageIDs, credential)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	_, past := asof.CutFrom(ctx)
	for rows.Next() {
		var sight attemptSight
		read, err := ScanMessageDelivery(rows, sight.columns()...)
		if err != nil {
			return nil, err
		}
		delivery, held := sight.shown(read)
		if !held {
			continue
		}
		if sight.withheld && past {
			delivery.Delivery, delivery.RequestedBy = "", nil
		}
		deliveries[delivery.MessageID] = append(deliveries[delivery.MessageID], delivery)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	var failed []FailedAttempt
	for _, attempts := range deliveries {
		failed = appendFailedMessageAttempts(failed, attempts)
	}
	if err := loadMessageAttemptTimes(ctx, q, failed); err != nil {
		return nil, err
	}
	return deliveries, nil
}

// LoadStoredMessageDeliveries reads every attempt of a message as it is stored, for a write that settles them: what its caller may
// read of an attempt does not decide what the write has to end.
func LoadStoredMessageDeliveries(ctx context.Context, q Queryer, messageID string) ([]model.MessageDelivery, error) {
	rows, err := q.Query(ctx, `select `+MessageDeliveryColumns+` from message_deliveries where message_id = $1 order by attempt`, messageID)
	if err != nil {
		return nil, err
	}
	attempts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.MessageDelivery, error) { return ScanMessageDelivery(row) })
	if err != nil {
		return nil, err
	}
	return attempts, loadMessageAttemptTimes(ctx, q, appendFailedMessageAttempts(nil, attempts))
}

func (s *Server) HydrateWrittenMessage(ctx context.Context, q Queryer, message *model.Message) error {
	deliveries, err := s.LoadMessageDeliveries(ctx, q, []string{message.ID})
	if err != nil {
		return err
	}
	message.Deliveries = deliveries[message.ID]
	return nil
}
