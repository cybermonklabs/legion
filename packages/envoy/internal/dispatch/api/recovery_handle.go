package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// recoveryPoint is the state a keyed message, broadcast, comment, upload, definition, status change
// or Legion outage write commits with its write. The route's writer and readers use the same T,
// fixed by bindRecoveryRoute.
type recoveryPoint interface {
	messageRecovery | broadcastRecovery | commentRecovery | statusChangeRecovery | uploadRecovery | definitionRecovery | outageRecovery
}

// recoveryHandle owns the stored shape of T. The route binding supplies it to the writer and
// uses it to decode the point before calling the route's replay or refusal code. Each route that
// keeps a point binds one handle, which reads and writes the point (recoveryPointRead, bind,
// queue) and, for a status change, owns its step records, which queueStatusChangeStep writes and
// resumedStatusChange reads, and its finish mark (markStatusChangeFinished).
type recoveryHandle[T recoveryPoint] struct {
	server *server
	repeat recoveryReplay
}

// recoveryReplay is how a repeat of a route that keeps a recovery point is answered. One value
// holds the choice, so no handle both resumes and replays a kept answer.
type recoveryReplay int

const (
	// replayFromPoint answers from the point: whatever the write still owes put on its way, then
	// what it made read again as it stands now. A write that delivers to sessions answers so.
	replayFromPoint recoveryReplay = iota
	// replayKeptAnswer answers with the success the key kept, as a keyed answer is replayed
	// (replayStoredAnswer), with its status, headers and successor values, and reads the point
	// only when no kept success remains. An upload or definition answers so.
	replayKeptAnswer
	// replayResumes takes over a key whose holder is gone before its point's mark, as a new
	// attempt that runs the steps the point does not hold (keyedRoute.resumes): the status
	// change, whose steps each commit.
	replayResumes
)

// recoveryRoute keeps the handler and keyed callbacks together once their point type is erased.
type recoveryRoute struct {
	handler http.HandlerFunc
	keyed   keyedRoute
	when    func(*http.Request) bool
}

// onlyWhen limits recovery to requests with this decoded body variant; the same handler still
// serves every variant.
func (route recoveryRoute) onlyWhen(when func(*http.Request) bool) recoveryRoute {
	route.when = when
	return route
}

func bindRecoveryRoute[T recoveryPoint](
	handle recoveryHandle[T], handler func(recoveryHandle[T]) http.HandlerFunc,
	replay func(http.ResponseWriter, *http.Request, T, []byte),
	refuse func(http.ResponseWriter, *http.Request, error, *T, error),
) recoveryRoute {
	var keyed keyedRoute
	keyed.resumes = handle.repeat == replayResumes
	keyed.replay = func(w http.ResponseWriter, r *http.Request, held heldRequestKey, stored []byte) {
		if handle.repeat == replayKeptAnswer && stored != nil {
			handle.server.replayStoredAnswer(w, r, keyed, held, false)
			return
		}
		point, err := handle.decode(held.recovery)
		if err != nil {
			handle.server.writeHandlerError(w, r, fmt.Errorf("read a recovery point: %w", err))
			return
		}
		// The replay names the audience from the events the first answer named, and calls it
		// unknown where that answer did (nameWriteRecipients); with no stored answer it names the
		// post it reads again (writeRefreshed), or calls its audience unknown.
		var previous struct {
			Recipients *model.WriteRecipients `json:"write_recipients"`
		}
		_ = json.Unmarshal(stored, &previous)
		handle.server.nameWriteRecipients(func(w http.ResponseWriter, r *http.Request) {
			replay(w, r, point, stored)
		}, previous.Recipients)(w, r)
	}
	if refuse != nil {
		keyed.refuse = func(w http.ResponseWriter, r *http.Request, err error, raw json.RawMessage) {
			if raw == nil {
				refuse(w, r, err, nil, nil)
				return
			}
			point, decodeErr := handle.decode(raw)
			if decodeErr != nil {
				refuse(w, r, err, nil, decodeErr)
				return
			}
			refuse(w, r, err, &point, nil)
		}
	}
	return recoveryRoute{handler: handler(handle), keyed: keyed}
}

func (recoveryHandle[T]) decode(raw json.RawMessage) (T, error) {
	var point T
	err := json.Unmarshal(raw, &point)
	return point, err
}

// recoveryPointRead adds a status change's step entries and moves in commit order. A key with
// no point reads null, and any other point reads as stored. The query must name request_keys
// without an alias.
const recoveryPointRead = `recovery || coalesce((
		select jsonb_build_object(
			'` + pointChanged + `', jsonb_agg(s.entry order by s.id),
			'` + pointMoved + `', coalesce(jsonb_agg(s.moved order by s.id) filter (where s.moved is not null), '[]'))
		from request_key_steps s
		where s.login = request_keys.login and s.idempotency_key = request_keys.idempotency_key
		having count(*) > 0), '{}')`

// A row cannot be bound after an attempt took it over, answered or already bound it.
const requestKeyRecoveryUpdate = `
	update request_keys set recovery = $4
	where login = $1 and idempotency_key = $2 and attempt = $3 and status is null and recovery is null
`

func (recoveryHandle[T]) bindArgs(ctx context.Context, point T) ([]any, error) {
	claim, keyed := ctx.Value(requestKeyClaimKey{}).(requestKeyClaim)
	if !keyed {
		return nil, nil
	}
	encoded, err := json.Marshal(point)
	if err != nil {
		return nil, fmt.Errorf("encode a recovery point: %w", err)
	}
	return []any{claim.login, claim.key, claim.attempt, encoded}, nil
}

// bind commits the point with the write it describes. A request without a key binds nothing.
// If another attempt took over the key, the write must roll back with the point.
func (handle recoveryHandle[T]) bind(ctx context.Context, tx pgx.Tx, point T) error {
	args, err := handle.bindArgs(ctx, point)
	if err != nil || args == nil {
		return err
	}
	tag, err := tx.Exec(ctx, requestKeyRecoveryUpdate, args...)
	if err != nil {
		return fmt.Errorf("commit a recovery point: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return errRequestKeyTakenOver
	}
	return nil
}

// queue binds the point in the write phase, so reading never takes a transaction ID. The batch
// reports a takeover after sending its writes; the transaction rolls all of them back together.
func (handle recoveryHandle[T]) queue(ctx context.Context, b *store.WriteBatch, point T) error {
	args, err := handle.bindArgs(ctx, point)
	if err != nil || args == nil {
		return err
	}
	b.Queue("commit a recovery point", requestKeyRecoveryUpdate, args...).Exec(func(tag pgconn.CommandTag) error {
		if tag.RowsAffected() == 0 {
			return errRequestKeyTakenOver
		}
		return nil
	})
	return nil
}

func readRequestKeyRecovery(ctx context.Context, pool *store.Pool, claim requestKeyClaim) (json.RawMessage, error) {
	var raw json.RawMessage
	err := pool.QueryRow(ctx, `
		select `+recoveryPointRead+` from request_keys where login = $1 and idempotency_key = $2 and attempt = $3
	`, claim.login, claim.key, claim.attempt).Scan(&raw)
	return raw, err
}

// resumedStatusChange reads the earlier attempt's point only after this attempt took the key
// over. A takeover with no point starts the same work as the first attempt.
func (handle recoveryHandle[T]) resumedStatusChange(ctx context.Context) (*T, error) {
	claim, keyed := ctx.Value(requestKeyClaimKey{}).(requestKeyClaim)
	if !keyed || claim.attempt == 1 {
		return nil, nil
	}
	pool, err := handle.server.readyPool()
	if err != nil {
		return nil, err
	}
	raw, err := readRequestKeyRecovery(ctx, pool, claim)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errRequestKeyTakenOver
	}
	if err != nil {
		return nil, fmt.Errorf("read the recovery point of a status change: %w", err)
	}
	if raw == nil {
		return nil, nil
	}
	point, err := handle.decode(raw)
	if err != nil {
		return nil, fmt.Errorf("read the recovery point of a status change: %w", err)
	}
	return &point, nil
}

// Key bookkeeping examines the same stored state before the route can interpret its point.

// requestKeyAnswersItself reports whether login's key holds a row this layer answers without
// running the handler: an answer it replays (or refuses as KEY_REUSED), a first request still
// running inside its lease (KEY_IN_FLIGHT), or one that committed a write and lost its holder
// (KEY_COMMITTED, or its recovery point). A key no row holds, one past its window and one whose
// holder died with nothing committed report false: a repeat of the first request runs the handler
// there. It judges no digest, since it runs before the body is spooled. It is how a check ahead of
// this layer (withinGoingRun, refuseUploadToAClosedIssue) leaves a repeat to be answered as its
// first request was, through lookUpRequestKeyAnswers.
func (s *server) requestKeyAnswersItself(ctx context.Context, login, key string) (bool, error) {
	var answers bool
	err := s.deps.Store.Pool.QueryRow(ctx, `
		select status is not null or coalesce(leased_at >= now() - make_interval(secs => $3), false)
		       or committed_at is not null or recovery is not null
		from request_keys
		where login = $1 and idempotency_key = $2 and created_at >= now() - make_interval(secs => $4)
	`, login, key, s.keyLease().Seconds(), contracts.IdempotencyKeyTTL.Seconds()).Scan(&answers)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("look up an idempotency key: %w", err)
	}
	return answers, nil
}

func (s *server) takeOverRequestKey(ctx context.Context, login, key string, attempt int, resumes bool) (pgconn.CommandTag, error) {
	if resumes {
		return s.deps.Store.Pool.Exec(ctx, `
			update request_keys set attempt = attempt + 1, leased_at = now()
			where login = $1 and idempotency_key = $2 and attempt = $3 and status is null
			  and (recovery is null or not coalesce((recovery->>'`+pointFinished+`')::boolean, false))
		`, login, key, attempt)
	}
	return s.deps.Store.Pool.Exec(ctx, `
		update request_keys set attempt = attempt + 1, leased_at = now()
		where login = $1 and idempotency_key = $2 and attempt = $3
		  and status is null and recovery is null and committed_at is null
	`, login, key, attempt)
}

// readHeldRequestKey reads the row login's key holds, its recovery point as every reader reads it
// (recoveryPointRead); found is false when it holds none.
func (s *server) readHeldRequestKey(ctx context.Context, login, key string) (held heldRequestKey, found bool, err error) {
	err = s.deps.Store.Pool.QueryRow(ctx, `
		select request_digest, method, path, attempt, status, headers, response,
		       response is not null, `+recoveryPointRead+`, coalesce((recovery->>'`+pointFinished+`')::boolean, false),
		       committed_at is not null,
		       leased_at is null or leased_at < now() - make_interval(secs => $3),
		       created_at < now() - make_interval(secs => $4)
		from request_keys where login = $1 and idempotency_key = $2
	`, login, key, s.keyLease().Seconds(), contracts.IdempotencyKeyTTL.Seconds()).Scan(
		&held.digest, &held.method, &held.path, &held.attempt, &held.status, &held.headers,
		&held.response, &held.kept, &held.recovery, &held.finished, &held.committed, &held.lapsed, &held.expired,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return held, false, nil
	}
	if err != nil {
		return held, false, fmt.Errorf("read an idempotency key: %w", err)
	}
	held.recipients = takeStoredWriteRecipients(held.headers)
	held.linkValues = takeSuccessorValues(held.headers)
	held.filePickerUpload = takeFilePickerUpload(held.headers)
	return held, true, nil
}

// writeUnjudgedKeyInFlight answers a repeat 409 KEY_IN_FLIGHT before its digest is judged
// (answerDrainedRepeat's Expect: 100-continue and drain-error answers), naming the recovery point
// login's key holds as it answers, as every reader reads it (recoveryPointRead), whatever the
// repeat's body; nil when the key holds no row. Only a route that shapes its refusals
// (keyedRoute.refuse) reads the point, and a read that fails is answered as the layer's other
// failed reads are. The read runs whatever the client does, bounded by keyedBookkeeping, as the
// drained repeat's read of the key does: net/http cancels the request's context once a read of its
// connection fails, which the drain-error answer follows.
func (s *server) writeUnjudgedKeyInFlight(w http.ResponseWriter, r *http.Request, route keyedRoute, login, key string) {
	var recovery json.RawMessage
	if route.refuse != nil {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), keyedBookkeeping)
		defer cancel()
		err := s.deps.Store.Pool.QueryRow(ctx, `
			select `+recoveryPointRead+` from request_keys where login = $1 and idempotency_key = $2
		`, login, key).Scan(&recovery)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			s.refuseKeyed(w, r, route, fmt.Errorf("read the recovery point of an idempotency key: %w", err), nil)
			return
		}
	}
	s.writeKeyInFlight(w, r, route, key, recovery)
}

// releaseRequestKey gives up claim's key when its handler answered nothing worth keeping. A row
// whose request committed nothing is deleted, so the next attempt runs the request again. One
// whose request committed a write - its recovery point, or any write markRequestKeyCommitted
// marked - keeps it, and is released at once, so the next attempt is answered from that point, or
// KEY_COMMITTED, rather than making the write a second time.
func (s *server) releaseRequestKey(ctx context.Context, claim requestKeyClaim) {
	bookkeeping, cancel := s.clock().WithTimeout(context.WithoutCancel(ctx), keyedBookkeeping)
	defer cancel()
	if _, err := s.deps.Store.Pool.Exec(bookkeeping, `
		with released as (
			update request_keys set leased_at = null
			where login = $1 and idempotency_key = $2 and attempt = $3 and status is null
			  and (recovery is not null or committed_at is not null)
		)
		delete from request_keys
		where login = $1 and idempotency_key = $2 and attempt = $3 and status is null
		  and recovery is null and committed_at is null
	`, claim.login, claim.key, claim.attempt); err != nil {
		slog.Error("dispatch: release a keyed request's key", "error", err)
	}
}

// markStatusChangeFinished writes in tx, the transaction that finishes the call
// (statusChangeRun.finish), into the recovery point of the keyed status change ctx carries the mark
// that every step of the call ran, with issue, the answer's issue, once the last step has run and
// before the call answers. A repeat that finds the mark is answered from the point, with that
// issue, and never takes the key over. Where tx writes the mark alone, its only write is to
// request_keys, which the commit step does not count (markRequestKeyCommitted); where it writes
// the comment on the named issue too, that step marks the key committed with it. The statement is
// scoped to the request's own claim, so an attempt whose key another attempt took over is refused
// (errRequestKeyTakenOver), and tx then rolls back with the comment. A request with no key marks
// nothing.
func markStatusChangeFinished(_ recoveryHandle[statusChangeRecovery], ctx context.Context, tx pgx.Tx, issue model.Issue) error {
	claim, keyed := ctx.Value(requestKeyClaimKey{}).(requestKeyClaim)
	if !keyed {
		return nil
	}
	encoded, err := json.Marshal(issue)
	if err != nil {
		return fmt.Errorf("mark a status change finished: %w", err)
	}
	tag, err := tx.Exec(ctx, `
		update request_keys set recovery = recovery || jsonb_build_object('`+pointFinished+`', true, '`+pointIssue+`', $4::jsonb)
		where login = $1 and idempotency_key = $2 and attempt = $3 and status is null
	`, claim.login, claim.key, claim.attempt, encoded)
	if err != nil {
		return fmt.Errorf("mark a status change finished: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return errRequestKeyTakenOver
	}
	return nil
}

// queueStatusChangeStep queues on b, the batch that runs right after the write phase of one step
// of a keyed status change (docs.Ledger.AfterWrites), the statement that writes the step into the
// call's recovery point, under the request key's claim the step carries (step.claim). It adds to
// the head the key holds, which is the call's point so far, since only the attempt that holds the
// key writes it: the ids of the events on the issue the call names (step.named) after
// namedLastSeq, its last_seq as the step read it under that issue's owner lock, when the step holds
// that lock (holdsNamed), and withdrawn, the ids of the asks that the named issue's own close
// withdrew. It adds a row of request_key_steps for each of entries, in order: the step's entry with
// its issue as the step's write answered it, which carries moved, what a step of an option changed
// (null for the named issue's own step), so no step rewrites the moves of the steps before it, and
// then an entry for each closed issue the step's reopen moved, which carries no move. The event
// ids exist, and the issue's last_seq and a close's closed_at are known, only once the batch has
// run, so the statement derives the ids in its own SQL, after the step's last event insert, and its
// callback reads them into events, the step's own events on the named issue
// (issueWriteResult.namedEvents).
// The statement is scoped to the request's own claim, so a step whose key another attempt took over
// rolls back (errRequestKeyTakenOver).
func queueStatusChangeStep(
	_ recoveryHandle[statusChangeRecovery],
	b *store.WriteBatch, step *issueWriteCallStep, entries []statusChangeEntry, moved *statusChangeMove, namedLastSeq int,
	holdsNamed bool, withdrawn []string, events *[]int64,
) error {
	encoded, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	var encodedMove any
	if moved != nil {
		if encodedMove, err = json.Marshal(*moved); err != nil {
			return err
		}
	}
	claim := step.claim
	b.Queue("write the recovery point of a status change", `
		with named as (
			select coalesce(array_agg(id order by id), '{}') as ids from events
			where $4 and issue_key = $5 and seq > $6
		), head as (
			update request_keys set recovery = jsonb_build_object(
				'`+pointEvents+`', coalesce(recovery -> '`+pointEvents+`', '[]') || to_jsonb(named.ids),
				'`+pointWithdrawn+`', coalesce(recovery -> '`+pointWithdrawn+`', '[]') || coalesce(to_jsonb($8::text[]), '[]'))
			from named
			where login = $1 and idempotency_key = $2 and attempt = $3 and status is null
			returning named.ids
		), step as (
			insert into request_key_steps (login, idempotency_key, entry, moved)
			select $1, $2, e.entry, case when e.ord = 1 then $9::jsonb end
			from head, jsonb_array_elements($7::jsonb) with ordinality as e(entry, ord)
			order by e.ord
		)
		select ids from head
	`, claim.login, claim.key, claim.attempt, holdsNamed, step.named, namedLastSeq, encoded, withdrawn, encodedMove,
	).QueryRow(func(row pgx.Row) error {
		err := row.Scan(events)
		if errors.Is(err, pgx.ErrNoRows) {
			return errRequestKeyTakenOver
		}
		return err
	})
	return nil
}

const (
	// owedKeyedSend is every keyed send whose key's holder is gone - it never answered, and its
	// lease lapsed or was released - with a targeted message and no attempt at all: the key as k,
	// its message as m, $1 the key's lease and $2 IdempotencyKeyTTL, in seconds. Its first two
	// conditions are the predicate of request_keys_owed_sends (migration 0137), the partial index
	// that keeps this read to the keyed sends still in flight.
	owedKeyedSend = `from request_keys k
		join messages m on m.id = (k.recovery ->> 'message_id')::uuid
		where k.recovery ? 'message_id' and k.status is null
		  and (k.leased_at is null or k.leased_at < now() - make_interval(secs => $1))
		  and k.created_at > now() - make_interval(secs => $2)
		  and m.target is not null
		  and not exists (select 1 from message_deliveries d where d.message_id = m.id)`
	// owedKeyedSendsQuery reads the keyed sends the sweep opens a first attempt for, oldest first,
	// $3 at a time.
	owedKeyedSendsQuery = `select m.id::text, k.recovery ->> 'delivery' ` + owedKeyedSend + `
		order by k.created_at
		limit $3`
)
