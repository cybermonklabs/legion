package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
	"golang.org/x/sync/errgroup"
)

// unconfirmedWriteError is the text a person reads on an attempt Dispatch expired. No reader
// decides anything by it: write_receipt_expired_at is the fact of that expiry.
const unconfirmedWriteError = "Not delivered: the session ended without confirming a transcript write or storing a reply. It may still receive this message if it resumes."
const writeReceiptMinGap = 100 * time.Millisecond
const writeReceiptLookupBound = 10 * time.Second
const writeReceiptLookupWorkers = 4

// Receipt evidence is independent of the outcome. completeMessageDelivery keeps a listener
// failure recoverable once the host accepted the Send; acceptance proves receipt, not a write.
// Only Dispatch's own missing-write failure may be corrected by a late receipt: a failed attempt
// is settled unless write_receipt_expired_at records that expiry, which reconcileWriteReceipt
// alone sets. A later host failure, stored reply or receipt that corrects the expiry clears it.
// A stored reply, host failure or withdrawal stays settled. The partial index message_write_receipts_due
// (migration 20261205040649) states the same predicate, so it keeps matching the worker's reads.
const messageDeliverySettledSQL = `(withdrawn_at is not null or reply_id is not null or
	(state = 'failed' and write_receipt_expired_at is null))`

// pendingWriteReceiptSQL is every read of the deadline worker: due selection, the next deadline,
// the recheck of a session not gone and the locked reconciliation. A stored reply, host failure,
// withdrawal or nonpending receipt takes the attempt out of all of them, even where an older build
// stored it and left write_receipt_due_at behind: that deadline causes no lookup and takes none of
// a pass's 100 rows from due work.
const pendingWriteReceiptSQL = `write_receipt = 'pending' and not ` + messageDeliverySettledSQL

func messageDeliverySettled(attempt model.MessageDelivery) bool {
	return attempt.WithdrawnAt != nil || attempt.ReplyID != nil ||
		attempt.State == model.DeliveryStateFailed && attempt.WriteReceiptExpiredAt == nil
}

// writeReceiptHorizon is the listener's gone horizon that Dispatch's boot read
// (ENVOY_SESSION_GONE_HORIZON), else its default, which the listener's session.GoneHorizon is.
func (s *server) writeReceiptHorizon() time.Duration {
	if s.deps.DeliveryGoneHorizon > 0 {
		return s.deps.DeliveryGoneHorizon
	}
	return contracts.SessionGoneHorizon
}

func (s *server) writeReceiptRetry() time.Duration {
	return max(writeReceiptMinGap, min(time.Minute, s.writeReceiptHorizon()/10))
}

// writtenInput is the write-receipts route's body: the actor, and Taken where the session reports
// a take whose transcript record is missing instead of a written one.
type writtenInput struct {
	Actor *model.Actor        `json:"actor"`
	Taken *model.DeliveryTake `json:"taken,omitempty"`
}

// takenProblem is why taken is no report of a take, or "" where it is one: row_unsaved carries
// nothing else; turn_incomplete names how its tool use was recorded, and tool names only where
// they are named.
func takenProblem(taken model.DeliveryTake) string {
	switch taken.Reason {
	case model.TakenRowUnsaved:
		if len(taken.Tools) != 0 || taken.ToolRecord != "" || taken.TurnEnded || taken.HistoryLost {
			return "taken with reason row_unsaved carries no other field"
		}
		return ""
	case model.TakenTurnIncomplete:
	default:
		return "taken.reason must be row_unsaved or turn_incomplete"
	}
	switch taken.ToolRecord {
	case model.TakenToolsNamed:
		if len(taken.Tools) == 0 || len(taken.Tools) > contracts.TakenToolNamesMax {
			return fmt.Sprintf("taken.tools must name 1 to %d tools where tool_record is named", contracts.TakenToolNamesMax)
		}
		for _, name := range taken.Tools {
			if strings.TrimSpace(name) == "" || len(name) > contracts.TakenToolNameMaxBytes {
				return fmt.Sprintf("each of taken.tools must be a name of 1 to %d bytes", contracts.TakenToolNameMaxBytes)
			}
		}
	case model.TakenToolsNone, model.TakenToolsUnknown:
		if len(taken.Tools) != 0 {
			return "taken.tools is only for tool_record named"
		}
	default:
		return "taken.tool_record must be named, none or unknown"
	}
	return ""
}

// writtenDelivery is POST /api/v2/messages/{id}/deliveries/{attempt}/write-receipts. It refuses a
// request without an Authorization header (403 ACCEPT_FORBIDDEN) before it reads the message or
// the attempt, as accept and recover do. Only the accepting session may confirm its native
// transcript write (403 ACCEPT_FORBIDDEN); a missing message or attempt is 404 MESSAGE_NOT_FOUND.
// It answers 200 the attempt and stored body, idempotently. Receipt evidence never replaces a
// reply, host failure or withdrawal, and a pending attempt's state remains the delivery sender's
// to settle. A receipt that corrects Dispatch's own expiry moves the attempt to sent and clears
// that expiry. A taken report stores write_receipt taken with what it knows of the take; a written
// receipt replaces it, and it never replaces a written one.
func (s *server) writtenDelivery(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) ||
		!requireBearerCaller(w, r, apicode.AcceptForbidden, "native write confirmation requires an agent bearer token") {
		return
	}
	input := v2Body[writtenInput](r)
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return
	}
	if input.Taken != nil {
		if problem := takenProblem(*input.Taken); problem != "" {
			writeError(w, r, apicode.MessageInput, problem)
			return
		}
	}
	number, err := strconv.Atoi(r.PathValue("attempt"))
	if err != nil || number < 1 || !fitsIntegerColumn(number) {
		writeError(w, r, apicode.MessageNotFound, "message delivery not found")
		return
	}
	ctx := r.Context()
	message, err := s.loadMessage(ctx, s.deps.Store.Pool, "", r.PathValue("id"))
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, r, apicode.MessageNotFound, "message not found")
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	var writtenAt time.Time
	attempt, err := scanMessageDelivery(tx.QueryRow(ctx, `select `+messageDeliveryColumns+`, now()
		from message_deliveries where message_id = $1 and attempt = $2 for update`, message.ID, number), &writtenAt)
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
		WriteJSON(w, http.StatusOK, acceptedDelivery{
			MessageDelivery: attempt, Body: message.Body, Answered: messageDeliverySettled(attempt),
		})
		return
	}
	// Acceptance and native confirmation can both arrive before the listener's send answers.
	// Preserve that sender's pending claim, envelope and duplicate result.
	reached := attempt.State != model.DeliveryStatePending && attempt.State != model.DeliveryStateSent && !messageDeliverySettled(attempt) &&
		(deref(attempt.WriteReceipt) == model.WriteReceiptPending || deref(attempt.WriteReceipt) == model.WriteReceiptUnconfirmed)
	updated := attempt
	updated.WriteReceipt = new(model.WriteReceiptWritten)
	updated.WrittenAt = new(writtenAt)
	updated.Taken = nil
	var taken []byte
	if input.Taken != nil {
		updated.WriteReceipt, updated.WrittenAt, updated.Taken = new(model.WriteReceiptTaken), nil, input.Taken
		if taken, err = json.Marshal(input.Taken); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	updated.HeldReason, updated.HeldAt = nil, nil
	if reached {
		updated.State, updated.Error = model.DeliveryStateSent, nil
		updated.WriteReceiptExpiredAt = nil
	}
	var event model.Event
	if updated.State != model.DeliveryStatePending {
		event = messageDeliveryReceipt(message, actor, updated, "")
	}
	err = store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		b.Queue("", `update message_deliveries set written_at = $6, write_receipt = $3,
			state = $4, error = $5, write_receipt_due_at = null, write_receipt_expired_at = $7,
			held_reason = null, held_at = null, taken = $8
			where message_id = $1 and attempt = $2 returning `+messageDeliveryColumns,
			message.ID, number, deref(updated.WriteReceipt), updated.State, updated.Error, updated.WrittenAt, updated.WriteReceiptExpiredAt, taken,
		).QueryRow(func(row pgx.Row) error {
			var err error
			updated, err = scanMessageDelivery(row)
			return err
		})
		if updated.State == model.DeliveryStatePending {
			// The sender appends the one settled receipt, including this evidence, and records
			// the session node the attempt reached (completeMessageDelivery).
			return nil
		}
		// A state transition and its session node share this batch and the receipt's cause.
		if err := s.deps.Events.QueueAppend(b, event, func(written model.Event) { event = written }); err != nil {
			return err
		}
		if reached {
			return graphstore.QueueSessionRecorded(b, attempt.SessionID, actor, attempt.CreatedAt, graphstore.LatestEvent)
		}
		return nil
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if event.ID != 0 {
		s.publish(ctx, event)
	}
	WriteJSON(w, http.StatusOK, acceptedDelivery{
		MessageDelivery: updated, Body: message.Body, Answered: messageDeliverySettled(updated),
	})
}

// No lease connection: the attempt row serializes every receipt, reply and expiry. Each process
// has its own pglisten wake, and startup rereads deadlines, including work a dead process left.
// It runs on a goroutine of its own, apart from the maintenance loop (RunMaintenanceSweep), so
// neither that loop nor its send calls hold it up.
func (s *server) runWriteReceipts(ctx context.Context, wake <-chan struct{}) {
	ctx = poolguard.WithTransactionTracking(ctx)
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
		from message_deliveries where write_receipt_due_at <= now() and `+pendingWriteReceiptSQL+`
		order by write_receipt_due_at, message_id, attempt limit 100`)
	if err != nil {
		return time.Time{}, err
	}
	due, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (dueWriteReceipt, error) {
		var due dueWriteReceipt
		err := row.Scan(&due.message, &due.attempt, &due.session, &due.due)
		return due, err
	})
	if err != nil {
		return time.Time{}, err
	}
	// Resolve each session once, without a transaction or pooled connection held. Only the
	// lookups run concurrently; reconciliation keeps the database's original due order.
	if s.deps.Envoy != nil && len(due) != 0 {
		type sessionLookup struct {
			id   string
			gone bool
		}
		bySession := make(map[string]int, len(due))
		sessions := make([]sessionLookup, 0, len(due))
		for _, row := range due {
			if _, exists := bySession[row.session]; !exists {
				bySession[row.session] = len(sessions)
				sessions = append(sessions, sessionLookup{id: row.session})
			}
		}
		group, lookups := errgroup.WithContext(ctx)
		group.SetLimit(writeReceiptLookupWorkers)
		for index := range sessions {
			if lookups.Err() != nil {
				break
			}
			group.Go(func() error {
				lookup, cancel := s.clock().WithTimeout(lookups, writeReceiptLookupBound)
				found, err := s.deps.Envoy.Session(lookup, sessions[index].id)
				cancel()
				// Failure means unknown, never gone. A live or unresponsive session
				// may be in an arbitrarily long model step.
				sessions[index].gone = errors.Is(err, envoy.ErrNotFound) || err == nil && found.State == envoy.StateGone
				return lookups.Err()
			})
		}
		if err := group.Wait(); err != nil {
			return time.Time{}, err
		}
		for index := range due {
			due[index].gone = sessions[bySession[due[index].session]].gone
		}
	}
	if err := ctx.Err(); err != nil {
		return time.Time{}, err
	}
	for _, row := range due {
		if err := s.reconcileWriteReceipt(ctx, row); err != nil {
			return time.Time{}, err
		}
	}
	var seconds *float64
	if err := s.deps.Store.Pool.QueryRow(ctx, `select extract(epoch from min(write_receipt_due_at) - now())
		from message_deliveries where write_receipt_due_at is not null and `+pendingWriteReceiptSQL).Scan(&seconds); err != nil {
		return time.Time{}, err
	}
	if seconds == nil {
		return time.Time{}, nil
	}
	return time.Now().Add(time.Duration(*seconds * float64(time.Second))), nil
}

func (s *server) reconcileWriteReceipt(ctx context.Context, row dueWriteReceipt) error {
	if !row.gone {
		// UPDATE takes the row lock and rechecks the exact deadline and pending predicate
		// against a concurrent writer's committed row. This branch appends no event.
		_, err := s.deps.Store.Pool.Exec(ctx, `update message_deliveries set write_receipt_due_at =
			case when coalesce(`+pendingWriteReceiptSQL+`, false)
				then now() + $4::bigint * interval '1 microsecond' end
			where message_id = $1 and attempt = $2 and write_receipt_due_at = $3`,
			row.message, row.attempt, row.due, s.writeReceiptRetry().Microseconds())
		return err
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var pending bool
	// The locked read gives the row lock, whether the receipt is still pending, and its handoff.
	locked, err := scanMessageDelivery(tx.QueryRow(ctx, `select `+messageDeliveryColumns+`,
		coalesce(`+pendingWriteReceiptSQL+`, false)
		from message_deliveries where message_id = $1 and attempt = $2
		and write_receipt_due_at = $3 for update`,
		row.message, row.attempt, row.due), &pending)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if !pending || deref(locked.Handoff) == model.HandoffRecorded {
		// An older release may have stored a reply or failure after selection without
		// knowing about deadlines. A session that recorded its handoff may still hold the Send,
		// so a gone one proves nothing about it: the attempt keeps its state and its pending
		// receipt. Cancel only the deadline we locked, never a newer one.
		if _, err := tx.Exec(ctx, `update message_deliveries set write_receipt_due_at = null
			where message_id = $1 and attempt = $2`, row.message, row.attempt); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	message, err := s.loadMessage(ctx, tx, "", row.message)
	if err != nil {
		return err
	}
	attempt, err := scanMessageDelivery(tx.QueryRow(ctx, `update message_deliveries
		set write_receipt = 'unconfirmed', write_receipt_due_at = null, write_receipt_expired_at = now(),
			state = 'failed', error = $3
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

// recordDeliveryHandoff is POST /api/v2/messages/{id}/deliveries/{attempt}/handoffs: the
// accepting session records that it is handing the Send to its host now, before it does. A gone
// session's recorded handoff is never failed for want of a receipt (reconcileWriteReceipt), and
// the view reads it as handed over. It answers idempotently: a repeat keeps the first
// handed_over_at. A settled attempt is answered as it stands.
func (s *server) recordDeliveryHandoff(w http.ResponseWriter, r *http.Request) {
	s.writeDeliveryHandoff(w, r, handoffWrite{
		bearer:    "a handoff record requires an agent bearer token",
		forbidden: "only the accepting session may record its handoff",
		stands: func(attempt model.MessageDelivery) bool {
			return attempt.HandedOverAt != nil || messageDeliverySettled(attempt)
		},
		set: `handoff = 'recorded', handed_over_at = now()`,
	})
}

// clearDeliveryHandoff is POST /api/v2/messages/{id}/deliveries/{attempt}/handoff-clears: the
// accepting session clears its handoff record of an attempt whose host refused the Send having
// written nothing, so that once the session is gone the deadline fails the attempt as it fails one
// never handed over. The deadline drops a recorded attempt's due time (reconcileWriteReceipt), so a
// clear that finds a pending receipt with none sets it now, and the next pass reads the session;
// one that finds a due time keeps it. Only the session knows whether an earlier offer may have
// written, so Dispatch refuses a clear only where it knows the attempt is past its handoff: a
// written or taken receipt, or a settled attempt. It answers that attempt as it stands, as it
// answers a repeat and an attempt with no record.
func (s *server) clearDeliveryHandoff(w http.ResponseWriter, r *http.Request) {
	s.writeDeliveryHandoff(w, r, handoffWrite{
		bearer:    "a handoff clear requires an agent bearer token",
		forbidden: "only the accepting session may clear its handoff",
		stands: func(attempt model.MessageDelivery) bool {
			receipt := deref(attempt.WriteReceipt)
			return attempt.HandedOverAt == nil || receipt == model.WriteReceiptWritten || receipt == model.WriteReceiptTaken ||
				messageDeliverySettled(attempt)
		},
		set: `handoff = 'pending', handed_over_at = null,
			write_receipt_due_at = coalesce(write_receipt_due_at, case when write_receipt = 'pending' then now() end)`,
	})
}

// handoffWrite is what a handoff route does to the attempt: the messages of its refusals, whether
// it answers the attempt as it stands, and else the columns its update sets.
type handoffWrite struct {
	bearer, forbidden string
	stands            func(model.MessageDelivery) bool
	set               string
}

// writeDeliveryHandoff serves a handoff route. It refuses as writtenDelivery does, and answers 200
// the attempt and stored body. The answer appends the attempt's receipt event once its sender has
// settled it, so an open view reads the handoff.
func (s *server) writeDeliveryHandoff(w http.ResponseWriter, r *http.Request, write handoffWrite) {
	if !s.requireAuthenticated(w, r) || !requireBearerCaller(w, r, apicode.AcceptForbidden, write.bearer) {
		return
	}
	input := v2Body[actorInput](r)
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
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, r, apicode.MessageNotFound, "message not found")
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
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
		writeError(w, r, apicode.AcceptForbidden, write.forbidden)
		return
	}
	if write.stands(attempt) {
		WriteJSON(w, http.StatusOK, acceptedDelivery{
			MessageDelivery: attempt, Body: message.Body, Answered: messageDeliverySettled(attempt),
		})
		return
	}
	var event model.Event
	err = store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		b.Queue("", `update message_deliveries set `+write.set+`
			where message_id = $1 and attempt = $2 returning `+messageDeliveryColumns,
			message.ID, number,
		).QueryRow(func(row pgx.Row) error {
			var err error
			attempt, err = scanMessageDelivery(row)
			return err
		})
		return nil
	})
	if err == nil && attempt.State != model.DeliveryStatePending {
		// The sender appends the one settled receipt of a pending attempt, which then carries
		// the handoff (completeMessageDelivery).
		event, err = s.appendEvent(ctx, tx, messageDeliveryReceipt(message, actor, attempt, ""))
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if event.ID != 0 {
		s.publish(ctx, event)
	}
	WriteJSON(w, http.StatusOK, acceptedDelivery{
		MessageDelivery: attempt, Body: message.Body, Answered: messageDeliverySettled(attempt),
	})
}
