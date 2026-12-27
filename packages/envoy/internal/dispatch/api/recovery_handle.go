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

type recoveryPoint interface {
	messageRecovery | broadcastRecovery | commentRecovery | statusChangeRecovery | uploadRecovery | definitionRecovery | outageRecovery | runReportRecovery
}

type recoveryHandle[T recoveryPoint] struct {
	server *server
	repeat recoveryReplay
}

type recoveryReplay int

const (
	replayFromPoint recoveryReplay = iota
	replayKeptAnswer
	replayResumes
)

type recoveryRoute struct {
	handler http.HandlerFunc
	keyed   keyedRoute
	when    func(*http.Request) bool
}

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

const recoveryPointRead = `recovery || coalesce((
		select jsonb_build_object(
			'` + pointChanged + `', jsonb_agg(s.entry order by s.id),
			'` + pointMoved + `', coalesce(jsonb_agg(s.moved order by s.id) filter (where s.moved is not null), '[]'))
		from request_key_steps s
		where s.login = request_keys.login and s.idempotency_key = request_keys.idempotency_key
		having count(*) > 0), '{}')`

const requestKeyRecoveryUpdate = `
	update request_keys set recovery = $5
	where login = $1 and idempotency_key = $2 and attempt = $3 and holder = $4 and status is null and recovery is null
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
	return []any{claim.login, claim.key, claim.attempt, claim.holder, encoded}, nil
}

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
		select `+recoveryPointRead+` from request_keys
		where login = $1 and idempotency_key = $2 and attempt = $3 and holder = $4
	`, claim.login, claim.key, claim.attempt, claim.holder).Scan(&raw)
	return raw, err
}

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

func (s *server) takeOverRequestKey(ctx context.Context, login, key string, held heldRequestKey, resumes bool) (requestKeyClaim, bool, error) {
	var row pgx.Row
	if resumes {
		row = s.deps.Store.Pool.QueryRow(ctx, `
			update request_keys set attempt = attempt + 1, holder = default, leased_at = now()
			where login = $1 and idempotency_key = $2 and attempt = $3 and holder is not distinct from $4 and status is null
			  and (recovery is null or not coalesce((recovery->>'`+pointFinished+`')::boolean, false))
			returning attempt, holder
		`, login, key, held.attempt, held.holder)
	} else {
		row = s.deps.Store.Pool.QueryRow(ctx, `
			update request_keys set attempt = attempt + 1, holder = default, leased_at = now()
			where login = $1 and idempotency_key = $2 and attempt = $3 and holder is not distinct from $4
			  and status is null and recovery is null and committed_at is null
			returning attempt, holder
		`, login, key, held.attempt, held.holder)
	}
	claim := requestKeyClaim{login: login, key: key}
	err := row.Scan(&claim.attempt, &claim.holder)
	if errors.Is(err, pgx.ErrNoRows) {
		return claim, false, nil
	}
	return claim, err == nil, err
}

func (s *server) readHeldRequestKey(ctx context.Context, login, key string) (held heldRequestKey, found bool, err error) {
	err = s.deps.Store.Pool.QueryRow(ctx, `
		select request_digest, method, path, attempt, holder, status, headers, response,
		       response is not null, `+recoveryPointRead+`, coalesce((recovery->>'`+pointFinished+`')::boolean, false),
		       committed_at is not null,
		       leased_at is null or leased_at < now() - make_interval(secs => $3),
		       created_at < now() - make_interval(secs => $4)
		from request_keys where login = $1 and idempotency_key = $2
	`, login, key, s.keyLease().Seconds(), contracts.IdempotencyKeyTTL.Seconds()).Scan(
		&held.digest, &held.method, &held.path, &held.attempt, &held.holder, &held.status, &held.headers,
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
	filterKeyedHeaders(held.headers)
	delete(held.headers, tokenExpiresHeader)
	return held, true, nil
}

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

func (s *server) releaseRequestKey(ctx context.Context, claim requestKeyClaim) {
	bookkeeping, cancel := s.clock().WithTimeout(context.WithoutCancel(ctx), keyedBookkeeping)
	defer cancel()
	if _, err := s.deps.Store.Pool.Exec(bookkeeping, `
		with released as (
			update request_keys set leased_at = null
			where login = $1 and idempotency_key = $2 and attempt = $3 and holder = $4 and status is null
			  and (recovery is not null or committed_at is not null)
		)
		delete from request_keys
		where login = $1 and idempotency_key = $2 and attempt = $3 and holder = $4 and status is null
		  and recovery is null and committed_at is null
	`, claim.login, claim.key, claim.attempt, claim.holder); err != nil {
		slog.Error("dispatch: release a keyed request's key", "error", err)
	}
}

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
		update request_keys set recovery = recovery || jsonb_build_object('`+pointFinished+`', true, '`+pointIssue+`', $5::jsonb)
		where login = $1 and idempotency_key = $2 and attempt = $3 and holder = $4 and status is null
	`, claim.login, claim.key, claim.attempt, claim.holder, encoded)
	if err != nil {
		return fmt.Errorf("mark a status change finished: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return errRequestKeyTakenOver
	}
	return nil
}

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
			where $5 and issue_key = $6 and seq > $7
		), head as (
			update request_keys set recovery = jsonb_build_object(
				'`+pointEvents+`', coalesce(recovery -> '`+pointEvents+`', '[]') || to_jsonb(named.ids),
				'`+pointWithdrawn+`', coalesce(recovery -> '`+pointWithdrawn+`', '[]') || coalesce(to_jsonb($9::text[]), '[]'))
			from named
			where login = $1 and idempotency_key = $2 and attempt = $3 and holder = $4 and status is null
			returning named.ids
		), step as (
			insert into request_key_steps (login, idempotency_key, entry, moved)
			select $1, $2, e.entry, case when e.ord = 1 then $10::jsonb end
			from head, jsonb_array_elements($8::jsonb) with ordinality as e(entry, ord)
			order by e.ord
		)
		select ids from head
	`, claim.login, claim.key, claim.attempt, claim.holder, holdsNamed, step.named, namedLastSeq, encoded, withdrawn, encodedMove,
	).QueryRow(func(row pgx.Row) error {
		err := row.Scan(events)
		if errors.Is(err, pgx.ErrNoRows) {
			return errRequestKeyTakenOver
		}
		return err
	})
	return nil
}
