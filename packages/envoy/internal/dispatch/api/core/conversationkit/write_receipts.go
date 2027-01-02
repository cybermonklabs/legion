package conversationkit

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// WriteReceiptRequired is the one value of a take's write_receipt: the take promises its session's write receipt.
const WriteReceiptRequired = "required"

// A ReceiptTry is one try of a post's delivery: the post, the target and the attempt.
type ReceiptTry struct {
	PostID  string
	Target  string
	Attempt int
}

// An OpenWriteReceipt is a try whose promise is pending, and the session that took it.
type OpenWriteReceipt struct {
	ReceiptTry
	SessionID string
}

// PromiseWriteReceipt is a take's promise of its session's write receipt, in the take's transaction tx after
// session took try. A nil value promises nothing and writes nothing, and it answers nil. WriteReceiptRequired
// steps the try to pending and answers the try as stored. Any other value is refused 400 INVALID_INPUT with the
// input write_receipt.
func PromiseWriteReceipt(ctx context.Context, tx pgx.Tx, try ReceiptTry, session string, value *string) (*model.CommentDelivery, error) {
	if value == nil {
		return nil, nil
	}
	if *value != WriteReceiptRequired {
		return nil, core.InputErrorf("write_receipt", apicode.InvalidInput,
			"write_receipt is %q, and a take promises a receipt with %s or leaves the member out", *value, WriteReceiptRequired)
	}
	stored, err := stepWriteReceipt(ctx, tx, try, session, model.WriteReceiptPending, nil)
	if err != nil {
		return nil, fmt.Errorf("promise the write receipt of attempt %d of %s: %w", try.Attempt, try.PostID, err)
	}
	return &stored, nil
}

// RecordWriteReceipt stores the write receipt value, written or not_written, that session gives for attempt of
// comment, in the caller's transaction tx, and answers the try as stored with the events it appended. A try
// that no session took is refused 409 WRITE_RECEIPT_UNACCEPTED, one that another session took 403
// ACCEPT_FORBIDDEN, and an attempt the post does not have 404 DELIVERY_NOT_FOUND. A try that already holds
// written or not_written answers as stored and appends nothing; any other moves to value and appends
// comment.written. Another value is refused 400 INVALID_INPUT with the input write_receipt.
func (s *Server) RecordWriteReceipt(
	ctx context.Context, tx pgx.Tx, comment model.Comment, attempt int, session model.Actor, value string,
) (model.CommentDelivery, []model.Event, error) {
	if value != model.WriteReceiptWritten && value != model.WriteReceiptNotWritten {
		return model.CommentDelivery{}, nil, core.InputErrorf("write_receipt", apicode.InvalidInput,
			"write_receipt is %q, and a session reports %s or %s", value, model.WriteReceiptWritten, model.WriteReceiptNotWritten)
	}
	try, err := lockWriteReceiptTry(ctx, tx, comment.ID, attempt, session.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return model.CommentDelivery{}, nil, apicode.Refuse(apicode.DeliveryNotFound, "comment %s has no delivery attempt %d", comment.ID, attempt)
	}
	if err != nil {
		return model.CommentDelivery{}, nil, err
	}
	switch {
	case try.AcceptedAt == nil:
		return model.CommentDelivery{}, nil, apicode.Refuse(apicode.WriteReceiptUnaccepted,
			"no session took attempt %d, so none has the post to report saved or not", attempt)
	case !AttemptIsFor(core.Deref(try.SessionID), session.ID):
		return model.CommentDelivery{}, nil, apicode.Refuse(apicode.AcceptForbidden,
			"only the session that took the attempt reports whether the post is saved")
	}
	if stored := core.Deref(try.WriteReceipt); stored == model.WriteReceiptWritten || stored == model.WriteReceiptNotWritten {
		return try, nil, nil
	}
	stepped, err := stepWriteReceipt(ctx, tx, ReceiptTry{PostID: comment.ID, Target: try.Target, Attempt: attempt}, session.ID, value, nil)
	if err != nil {
		return model.CommentDelivery{}, nil, fmt.Errorf("record the write receipt of attempt %d of %s: %w", attempt, comment.ID, err)
	}
	event, err := s.appendWriteReceipt(ctx, tx, comment, session, stepped)
	if err != nil {
		return model.CommentDelivery{}, nil, err
	}
	return stepped, []model.Event{event}, nil
}

// SettleWriteReceipt leaves unconfirmed the promise of open, in the caller's transaction tx, once the caller
// found its session gone, and appends comment.written by actor. A try that is no longer pending is left as it
// is, and it answers no event.
func (s *Server) SettleWriteReceipt(
	ctx context.Context, tx pgx.Tx, comment model.Comment, open OpenWriteReceipt, actor model.Actor,
) ([]model.Event, error) {
	pending := model.WriteReceiptPending
	settled, err := stepWriteReceipt(ctx, tx, open.ReceiptTry, open.SessionID, model.WriteReceiptUnconfirmed, &pending)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("settle the write receipt of attempt %d of %s: %w", open.Attempt, open.PostID, err)
	}
	event, err := s.appendWriteReceipt(ctx, tx, comment, actor, settled)
	if err != nil {
		return nil, err
	}
	return []model.Event{event}, nil
}

func (s *Server) appendWriteReceipt(
	ctx context.Context, tx pgx.Tx, comment model.Comment, actor model.Actor, stored model.CommentDelivery,
) (model.Event, error) {
	if stored.WriteReceipt == nil || stored.WriteReceiptAt == nil {
		return model.Event{}, fmt.Errorf("attempt %d of %s holds no write receipt after its step", stored.Attempt, comment.ID)
	}
	return s.AppendEvent(ctx, tx, model.CommentWritten.New(core.CommentOwner(comment).Event(actor), actor, model.CommentWrittenEventPayload{
		CommentID: comment.ID, Attempt: stored.Attempt, SessionID: core.Deref(stored.SessionID), Target: stored.Target,
		DirectSessionID: core.Deref(comment.DirectSessionID), WriteReceipt: *stored.WriteReceipt, WriteReceiptAt: *stored.WriteReceiptAt,
	}))
}

// OpenWriteReceipts answers at most limit tries whose promise has been pending longer than grace, after the
// try after in the order of their session, post, target and attempt.
func OpenWriteReceipts(ctx context.Context, q core.Queryer, after *OpenWriteReceipt, grace time.Duration, limit int) ([]OpenWriteReceipt, error) {
	var session, post, target *string
	attempt := 0
	if after != nil {
		session, post, target, attempt = &after.SessionID, &after.PostID, &after.Target, after.Attempt
	}
	rows, err := q.Query(ctx, `
		select comment_id::text, target, attempt, session_id from comment_deliveries
		where write_receipt = '`+model.WriteReceiptPending+`' and write_receipt_at < now() - $1::interval
		  and ($2::text is null or (session_id, comment_id, target, attempt) > ($2::text, $3::uuid, $4::text, $5::int))
		order by session_id, comment_id, target, attempt
		limit $6
	`, IntervalOf(grace), session, post, target, attempt, limit)
	if err != nil {
		return nil, fmt.Errorf("read the open write receipts: %w", err)
	}
	open, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (OpenWriteReceipt, error) {
		var receipt OpenWriteReceipt
		err := row.Scan(&receipt.PostID, &receipt.Target, &receipt.Attempt, &receipt.SessionID)
		return receipt, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the open write receipts: %w", err)
	}
	return open, nil
}

func lockWriteReceiptTry(ctx context.Context, tx pgx.Tx, post string, attempt int, session string) (model.CommentDelivery, error) {
	return ScanCommentDelivery(tx.QueryRow(ctx, `
		select `+inboxsql.CommentDeliveryColumns+`
		from comment_deliveries
		where comment_id = $1 and attempt = $2
		order by accepted_at is not null and session_id = $3 desc, target = 'session:' || $3::text desc, target
		limit 1
		for update
	`, post, attempt, session))
}

func stepWriteReceipt(
	ctx context.Context, tx pgx.Tx, try ReceiptTry, session, proposed string, from *string,
) (model.CommentDelivery, error) {
	return ScanCommentDelivery(tx.QueryRow(ctx, `
		update comment_deliveries set `+model.WriteReceiptStepSQL("$5::text")+`
		where comment_id = $1 and target = $2 and attempt = $3 and accepted_at is not null and session_id = $4
		  and ($6::text is null or write_receipt = $6::text)
		returning `+inboxsql.CommentDeliveryColumns,
		try.PostID, try.Target, try.Attempt, session, proposed, from))
}
