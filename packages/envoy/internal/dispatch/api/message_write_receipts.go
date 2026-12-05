package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/session"
	"golang.org/x/sync/errgroup"
)

const unconfirmedWriteError = "Not delivered: the session ended without confirming a transcript write or storing a reply. It may still receive this message if it resumes."
const writeReceiptMinGap = 100 * time.Millisecond
const writeReceiptLookupBound = 10 * time.Second
const writeReceiptLookupWorkers = 4

func (s *server) writeReceiptHorizon() time.Duration {
	if s.deps.DeliveryGoneHorizon > 0 {
		return s.deps.DeliveryGoneHorizon
	}
	return session.GoneHorizon
}

func (s *server) writeReceiptRetry() time.Duration {
	return max(writeReceiptMinGap, min(time.Minute, s.writeReceiptHorizon()/10))
}

// writtenDelivery records positive native-host evidence, not acceptance or queue success.
// It shares the attempt row lock with replies and expiry. A reply already stored stays authoritative.
func (s *server) writtenDelivery(w http.ResponseWriter, r *http.Request) {
	var input actorInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return
	}
	number, err := strconv.Atoi(r.PathValue("attempt"))
	if err != nil || number < 1 || !fitsIntegerColumn(number) {
		writeError(w, r, apicode.MessageNotFound, "message delivery not found")
		return
	}
	ctx := r.Context()
	message, err := s.loadMessage(ctx, s.deps.Store.Pool, "", r.PathValue("id"))
	if err != nil {
		writeError(w, r, apicode.MessageNotFound, "message not found")
		return
	}
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	attempt, err := scanMessageDelivery(tx.QueryRow(ctx, `select `+messageDeliveryColumns+`
		from message_deliveries where message_id = $1 and attempt = $2 for update`, message.ID, number))
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, r, apicode.MessageNotFound, "message delivery not found")
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if actor.Kind != "session" || actor.ID != attempt.SessionID || attempt.AcceptedAt == nil {
		writeError(w, r, apicode.AcceptForbidden, "only the accepting session may confirm its transcript write")
		return
	}
	if attempt.WrittenAt != nil {
		WriteJSON(w, http.StatusOK, acceptedDelivery{MessageDelivery: attempt, Body: message.Body})
		return
	}
	updated, err := scanMessageDelivery(tx.QueryRow(ctx, `
		update message_deliveries set written_at = now(),
			write_receipt = case when state = 'failed' and write_receipt is distinct from 'unconfirmed'
				and write_receipt_due_at is null then write_receipt else 'written' end,
			state = case when reply_id is null and (write_receipt_due_at is not null or write_receipt = 'unconfirmed')
				then 'sent' else state end,
			error = case when reply_id is null and (write_receipt_due_at is not null or write_receipt = 'unconfirmed')
				then null else error end,
			write_receipt_due_at = null
		where message_id = $1 and attempt = $2 returning `+messageDeliveryColumns, message.ID, number))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	event, err := s.appendEvent(ctx, tx, messageDeliveryReceipt(message, actor, updated, ""))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(ctx, event)
	WriteJSON(w, http.StatusOK, acceptedDelivery{MessageDelivery: updated, Body: message.Body})
}

// No lease connection: the attempt row serializes every receipt, reply and expiry. Each process
// has its own pglisten wake, and startup rereads deadlines, including work a dead process left.
func (s *server) runWriteReceipts(ctx context.Context, wake <-chan struct{}) {
	ctx = store.WithTransactionTracking(ctx)
	duty.RunWoken(ctx, duty.WokenLoop{
		Wake: wake, MinGap: writeReceiptMinGap,
		Pass: func(ctx context.Context) time.Time {
			next, err := s.writeReceiptPass(ctx)
			if err != nil && ctx.Err() == nil {
				slog.Warn("dispatch: reconcile accepted transcript writes", "error", err)
				return time.Now().Add(s.writeReceiptRetry())
			}
			return next
		},
	})
}

type dueWriteReceipt struct {
	message string
	attempt int
	session string
	due     time.Time
	gone    bool // Listener result, collected before due-order reconciliation.
}

func (s *server) writeReceiptPass(ctx context.Context) (time.Time, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select message_id::text, attempt, session_id, write_receipt_due_at
		from message_deliveries where write_receipt_due_at <= now() and withdrawn_at is null
		order by write_receipt_due_at, message_id, attempt limit 100`)
	if err != nil {
		return time.Time{}, err
	}
	var due []dueWriteReceipt
	for rows.Next() {
		var row dueWriteReceipt
		if err := rows.Scan(&row.message, &row.attempt, &row.session, &row.due); err != nil {
			rows.Close()
			return time.Time{}, err
		}
		due = append(due, row)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return time.Time{}, err
	}
	// Resolve independently, without a transaction or pooled connection held. Only the
	// lookups run concurrently; reconciliation keeps the database's original due order.
	if s.deps.Envoy != nil && len(due) != 0 {
		group, lookups := errgroup.WithContext(ctx)
		group.SetLimit(writeReceiptLookupWorkers)
		for index := range due {
			if lookups.Err() != nil {
				break
			}
			group.Go(func() error {
				lookup, cancel := s.clock().WithTimeout(lookups, writeReceiptLookupBound)
				found, err := s.deps.Envoy.Session(lookup, due[index].session)
				cancel()
				// Failure means unknown, never gone. A live or unresponsive session
				// may be in an arbitrarily long model step.
				due[index].gone = errors.Is(err, envoy.ErrNotFound) || err == nil && found.State == envoy.StateGone
				return lookups.Err()
			})
		}
		if err := group.Wait(); err != nil {
			return time.Time{}, err
		}
	}
	if err := ctx.Err(); err != nil {
		return time.Time{}, err
	}
	for _, row := range due {
		if err := s.reconcileWriteReceipt(ctx, row, row.gone); err != nil {
			return time.Time{}, err
		}
	}
	var seconds *float64
	if err := s.deps.Store.Pool.QueryRow(ctx, `select extract(epoch from min(write_receipt_due_at) - now())
		from message_deliveries where write_receipt_due_at is not null and withdrawn_at is null`).Scan(&seconds); err != nil {
		return time.Time{}, err
	}
	if seconds == nil {
		return time.Time{}, nil
	}
	return time.Now().Add(time.Duration(*seconds * float64(time.Second))), nil
}

func (s *server) reconcileWriteReceipt(ctx context.Context, row dueWriteReceipt, gone bool) error {
	message, err := s.loadMessage(ctx, s.deps.Store.Pool, "", row.message)
	if err != nil {
		return err
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	attempt, err := scanMessageDelivery(tx.QueryRow(ctx, `select `+messageDeliveryColumns+`
		from message_deliveries where message_id = $1 and attempt = $2
		and write_receipt_due_at = $3 and write_receipt = 'pending' and reply_id is null
		and withdrawn_at is null for update`,
		row.message, row.attempt, row.due))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if !gone {
		_, err = tx.Exec(ctx, `update message_deliveries set write_receipt_due_at = now() + $3::bigint * interval '1 microsecond'
			where message_id = $1 and attempt = $2`, row.message, row.attempt, s.writeReceiptRetry().Microseconds())
		if err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	attempt, err = scanMessageDelivery(tx.QueryRow(ctx, `update message_deliveries
		set write_receipt = 'unconfirmed', write_receipt_due_at = null, state = 'failed', error = $3
		where message_id = $1 and attempt = $2 returning `+messageDeliveryColumns,
		row.message, row.attempt, unconfirmedWriteError))
	if err != nil {
		return err
	}
	event, err := s.appendEvent(ctx, tx, messageDeliveryReceipt(message, model.Actor{Kind: "system", ID: "dispatch"}, attempt, ""))
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	s.publish(ctx, event)
	return nil
}
