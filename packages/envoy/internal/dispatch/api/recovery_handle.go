package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type recoveryPoint interface {
	messageRecovery | broadcastRecovery | commentRecovery | statusChangeRecovery | uploadRecovery | definitionRecovery | outageRecovery | runReportRecovery | issueAdmissionRecovery
}

type recoveryHandle[T recoveryPoint] struct{}

type recoverableWrite[T recoveryPoint] struct {
	write       func(http.ResponseWriter, *http.Request, recoveryHandle[T])
	replay      func(http.ResponseWriter, *http.Request, T, []byte)
	refuse      func(http.ResponseWriter, *http.Request, error, T)
	beforeClaim func(http.ResponseWriter, *http.Request, string, string, string) bool
	keepsAnswer bool
	resumes     bool
}

type recoveryRoute struct {
	handler http.HandlerFunc
	keyed   keyedRoute
}

func (route recoverableWrite[T]) on(s *server) recoveryRoute {
	var handle recoveryHandle[T]
	keyed := keyedRoute{resumes: route.resumes, replayBeforeClaim: route.beforeClaim}
	if route.refuse != nil {
		keyed.refuse = route.refuseKey
	}
	keyed.replay = func(w http.ResponseWriter, r *http.Request, held heldRequestKey, stored []byte) {
		if route.keepsAnswer && stored != nil {
			s.replayStoredAnswer(w, r, keyedRoute{}, held, false)
			return
		}
		point, err := handle.decode(held.recovery)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if mounted, ok := mountedRoute(r.Context()); ok && mounted.NoWriteRecipients {
			route.replay(w, r, point, stored)
			return
		}
		var previous struct {
			Recipients *model.WriteRecipients `json:"write_recipients"`
		}
		_ = json.Unmarshal(stored, &previous)
		s.nameWriteRecipients(func(w http.ResponseWriter, r *http.Request) {
			route.replay(w, r, point, stored)
		}, previous.Recipients)(w, r)
	}
	return recoveryRoute{
		handler: func(w http.ResponseWriter, r *http.Request) { route.write(w, r, handle) },
		keyed:   keyed,
	}
}

func (route recoverableWrite[T]) refuseKey(w http.ResponseWriter, r *http.Request, err error, recovery json.RawMessage) {
	var point T
	if recovery != nil {
		decoded, decodeErr := recoveryHandle[T]{}.decode(recovery)
		if decodeErr != nil {
			err = decodeErr
		}
		point = decoded
	}
	route.refuse(w, r, err, point)
}

func (recoveryHandle[T]) decode(recovery json.RawMessage) (T, error) {
	var point, none T
	if err := json.Unmarshal(recovery, &point); err != nil {
		return none, fmt.Errorf("read a recovery point: %w", err)
	}
	return point, nil
}

func (recoveryHandle[T]) args(ctx context.Context, point T) (args []any, keyed bool, err error) {
	claim, ok := ctx.Value(requestKeyClaimKey{}).(requestKeyClaim)
	if !ok {
		return nil, false, nil
	}
	encoded, err := json.Marshal(point)
	if err != nil {
		return nil, false, fmt.Errorf("encode a recovery point: %w", err)
	}
	return []any{claim.login, claim.key, claim.attempt, encoded, claim.createdAt}, true, nil
}

func (handle recoveryHandle[T]) bind(ctx context.Context, tx pgx.Tx, point T) error {
	args, keyed, err := handle.args(ctx, point)
	if err != nil || !keyed {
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
	args, keyed, err := handle.args(ctx, point)
	if err != nil || !keyed {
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

const requestKeyRecoveryUpdate = `
	update request_keys set recovery = $4
	where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $5 and status is null and recovery is null
`

const recoveryPointRead = `recovery || coalesce((
		select jsonb_build_object(
			'` + pointChanged + `', jsonb_agg(s.entry order by s.id),
			'` + pointMoved + `', coalesce(jsonb_agg(s.moved order by s.id) filter (where s.moved is not null), '[]'))
		from request_key_steps s
		where s.login = request_keys.login and s.idempotency_key = request_keys.idempotency_key
		having count(*) > 0), '{}')`

const (
	recoveryPointAbsent   = `recovery is null`
	recoveryPointStored   = `recovery is not null`
	recoveryPointFinished = `coalesce((recovery->>'` + pointFinished + `')::boolean, false)`
	recoveryPointAdmits   = `request_keys.recovery->>'admission_issue'`
)

func (s *server) keptRecovery(ctx context.Context, route keyedRoute, login, key string) (json.RawMessage, error) {
	return s.readRecovery(ctx, route, `login = $1 and idempotency_key = $2`, login, key)
}

func (s *server) claimRecovery(ctx context.Context, route keyedRoute, claim requestKeyClaim) (json.RawMessage, error) {
	return s.readRecovery(ctx, route, `login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $4`,
		claim.login, claim.key, claim.attempt, claim.createdAt)
}

func (s *server) readRecovery(ctx context.Context, route keyedRoute, held string, args ...any) (recovery json.RawMessage, err error) {
	if route.refuse == nil {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), keyedBookkeeping)
	defer cancel()
	err = s.deps.Store.Pool.QueryRow(ctx, `select `+recoveryPointRead+` from request_keys where `+held, args...).Scan(&recovery)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("read the recovery point of an idempotency key: %w", err)
	}
	return recovery, nil
}

type statusChangePoint struct {
	recoveryHandle[statusChangeRecovery]
}

func (point statusChangePoint) resumed(ctx context.Context, s *server) (*statusChangeRecovery, error) {
	claim, keyed := ctx.Value(requestKeyClaimKey{}).(requestKeyClaim)
	if !keyed || claim.attempt == 1 {
		return nil, nil
	}
	pool, err := s.readyPool()
	if err != nil {
		return nil, err
	}
	var recovery json.RawMessage
	err = pool.QueryRow(ctx, `
		select `+recoveryPointRead+` from request_keys
		where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $4
	`, claim.login, claim.key, claim.attempt, claim.createdAt).Scan(&recovery)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errRequestKeyTakenOver
	}
	if err != nil {
		return nil, fmt.Errorf("read the recovery point of a status change: %w", err)
	}
	if recovery == nil {
		return nil, nil
	}
	resumed, err := point.decode(recovery)
	if err != nil {
		return nil, err
	}
	return &resumed, nil
}

func (statusChangePoint) finish(ctx context.Context, tx pgx.Tx, issue model.Issue) error {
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
		where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $5 and status is null
	`, claim.login, claim.key, claim.attempt, encoded, claim.createdAt)
	if err != nil {
		return fmt.Errorf("mark a status change finished: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return errRequestKeyTakenOver
	}
	return nil
}

func (statusChangePoint) queueStep(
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
			where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $10 and status is null
			returning named.ids
		), step as (
			insert into request_key_steps (login, idempotency_key, entry, moved)
			select $1, $2, e.entry, case when e.ord = 1 then $9::jsonb end
			from head, jsonb_array_elements($7::jsonb) with ordinality as e(entry, ord)
			order by e.ord
		)
		select ids from head
	`, claim.login, claim.key, claim.attempt, holdsNamed, step.named, namedLastSeq, encoded, withdrawn, encodedMove, claim.createdAt,
	).QueryRow(func(row pgx.Row) error {
		err := row.Scan(events)
		if errors.Is(err, pgx.ErrNoRows) {
			return errRequestKeyTakenOver
		}
		return err
	})
	return nil
}
