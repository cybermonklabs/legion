package core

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

// RecoveryPointAdmits is the SQL of the issue whose admission a stored recovery point holds.
const RecoveryPointAdmits = `request_keys.recovery->>'admission_issue'`

// RecoveryPoint is each type of point that a write keeps with its rows, through a RecoveryHandle. A write with a
// point of its own adds the type here, and to keptPoint in the test of the projects that a request key names.
type RecoveryPoint interface {
	MessageRecovery | BroadcastRecovery | CommentRecovery | StatusChangeRecovery | IssueStateRecovery | UploadRecovery | DefinitionRecovery | OutageRecovery | RunReportRecovery | IssueAdmissionRecovery |
		NodeOperationsRecovery | AskRecovery | DecisionRecovery | InterruptRecovery
}

type RecoveryHandle[T RecoveryPoint] struct{}

type RecoverableWrite[T RecoveryPoint] struct {
	Write       func(http.ResponseWriter, *http.Request, RecoveryHandle[T])           `json:"-" dispatch:"private"`
	Replay      func(http.ResponseWriter, *http.Request, T, []byte)                   `json:"-" dispatch:"private"`
	Refuse      func(http.ResponseWriter, *http.Request, error, *T)                   `json:"-" dispatch:"private"`
	BeforeClaim func(http.ResponseWriter, *http.Request, string, string, string) bool `json:"-" dispatch:"private"`
	KeepsAnswer bool                                                                  `json:"-" dispatch:"private"`
	Resumes     bool                                                                  `json:"-" dispatch:"private"`
}

type RecoveryRoute struct {
	Handler http.HandlerFunc `json:"-" dispatch:"private"`
	Keyed   KeyedRoute       `json:"-" dispatch:"private"`
}

func (route RecoverableWrite[T]) On(s *Server) RecoveryRoute {
	var handle RecoveryHandle[T]
	keyed := KeyedRoute{Resumes: route.Resumes, ReplayBeforeClaim: route.BeforeClaim}
	if route.Refuse != nil {
		keyed.Refuse = route.refuseKeyed
	}
	keyed.Replay = s.ReplayFromPoint(route.KeepsAnswer, func(w http.ResponseWriter, r *http.Request, recovery json.RawMessage, stored []byte) {
		point, err := handle.decode(recovery)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		route.Replay(w, r, point, stored)
	})
	return RecoveryRoute{
		Handler: func(w http.ResponseWriter, r *http.Request) { route.Write(w, r, handle) },
		Keyed:   keyed,
	}
}

// ReplayFromPoint is the replay of a write that keeps a recovery point. replay answers a repeat from the
// point, with the recipients that stored, the answer that the key still holds, names. A repeat gets that
// answer as it was kept where the key holds no point and, if keepsAnswer, wherever it holds the answer.
func (s *Server) ReplayFromPoint(keepsAnswer bool, replay func(w http.ResponseWriter, r *http.Request, point json.RawMessage, stored []byte)) KeyedReplay {
	return func(w http.ResponseWriter, r *http.Request, held HeldRequestKey, stored []byte) {
		if held.Recovery == nil || keepsAnswer && stored != nil {
			s.ReplayStoredAnswer(w, r, KeyedRoute{}, held, false)
			return
		}
		if mounted, ok := MountedRoute(r.Context()); ok && mounted.NoWriteRecipients {
			replay(w, r, held.Recovery, stored)
			return
		}
		var previous struct {
			Recipients *model.WriteRecipients `json:"write_recipients"`
		}
		_ = json.Unmarshal(stored, &previous)
		s.NameWriteRecipients(func(w http.ResponseWriter, r *http.Request) {
			replay(w, r, held.Recovery, stored)
		}, previous.Recipients)(w, r)
	}
}

func (route RecoverableWrite[T]) refuseKeyed(w http.ResponseWriter, r *http.Request, err error, recovery json.RawMessage) {
	point, unread := RecoveryHandle[T]{}.stored(recovery)
	if unread != nil {
		err = unread
	}
	route.Refuse(w, r, err, point)
}

func (RecoveryHandle[T]) decode(recovery json.RawMessage) (T, error) {
	var point, none T
	if err := json.Unmarshal(recovery, &point); err != nil {
		return none, fmt.Errorf("read a recovery point: %w", err)
	}
	return point, nil
}

func (handle RecoveryHandle[T]) stored(recovery json.RawMessage) (*T, error) {
	if recovery == nil {
		return nil, nil
	}
	point, err := handle.decode(recovery)
	if err != nil {
		return nil, err
	}
	return &point, nil
}

func (RecoveryHandle[T]) args(ctx context.Context, point T) (args []any, keyed bool, err error) {
	claim, ok := ctx.Value(RequestKeyClaimKey{}).(RequestKeyClaim)
	if !ok {
		return nil, false, nil
	}
	encoded, err := json.Marshal(point)
	if err != nil {
		return nil, false, fmt.Errorf("encode a recovery point: %w", err)
	}
	return []any{claim.Login, claim.Key, claim.Attempt, encoded, claim.CreatedAt}, true, nil
}

// HoldUntilBound keeps another attempt under the request's key from taking it over until tx ends. It is for a write that
// binds its recovery point after other rows: the key takes its projects from the rows that the point names.
func (RecoveryHandle[T]) HoldUntilBound(ctx context.Context, tx pgx.Tx) error {
	claim, keyed := ctx.Value(RequestKeyClaimKey{}).(RequestKeyClaim)
	if !keyed {
		return nil
	}
	var tag pgconn.CommandTag
	err := store.AsOwner(ctx, tx, store.OwnerMaintainsRequestKeys, func(tx pgx.Tx) (err error) {
		tag, err = store.ExecLockWaitTag(ctx, tx, `
			select 1 from request_keys
			where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $4 and status is null and recovery is null
			for no key update
		`, claim.Login, claim.Key, claim.Attempt, claim.CreatedAt)
		return err
	})
	if err != nil {
		return fmt.Errorf("hold an idempotency key: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrRequestKeyTakenOver
	}
	return nil
}

func (handle RecoveryHandle[T]) Bind(ctx context.Context, tx pgx.Tx, point T) error {
	args, keyed, err := handle.args(ctx, point)
	if err != nil || !keyed {
		return err
	}
	var tag pgconn.CommandTag
	err = store.AsOwner(ctx, tx, store.OwnerMaintainsRequestKeys, func(tx pgx.Tx) (err error) {
		tag, err = tx.Exec(ctx, requestKeyRecoveryUpdate+RecoveryPointAbsent, args...)
		return err
	})
	if err != nil {
		return fmt.Errorf("commit a recovery point: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrRequestKeyTakenOver
	}
	return nil
}

func (handle RecoveryHandle[T]) Queue(ctx context.Context, b *store.WriteBatch, point T) error {
	args, keyed, err := handle.args(ctx, point)
	if err != nil || !keyed {
		return err
	}
	store.QueueAsOwner(b, store.OwnerMaintainsRequestKeys, func(b *store.WriteBatch) {
		b.Queue("commit a recovery point", requestKeyRecoveryUpdate+RecoveryPointAbsent, args...).Exec(func(tag pgconn.CommandTag) error {
			if tag.RowsAffected() == 0 {
				return ErrRequestKeyTakenOver
			}
			return nil
		})
	})
	return nil
}

const RecoveryPointRead = `case when recovery ? '` + PointOutside + `' then null else recovery || coalesce((
		select jsonb_build_object(
			'` + pointChanged + `', jsonb_agg(s.entry order by s.id),
			'` + pointMoved + `', coalesce(jsonb_agg(s.moved order by s.id) filter (where s.moved is not null), '[]'))
		from request_key_steps s
		where s.login = request_keys.login and s.idempotency_key = request_keys.idempotency_key
		having count(*) > 0), '{}') end`

type StatusChangePoint struct {
	RecoveryHandle[StatusChangeRecovery] `dispatch:"private"`
}

func (point StatusChangePoint) Resumed(ctx context.Context, s *Server) (*StatusChangeRecovery, error) {
	claim, keyed := ctx.Value(RequestKeyClaimKey{}).(RequestKeyClaim)
	if !keyed || claim.Attempt == 1 {
		return nil, nil
	}
	pool, err := s.ReadyPool()
	if err != nil {
		return nil, err
	}
	var recovery json.RawMessage
	err = store.AsOwnerIn(ctx, pool, store.OwnerMaintainsRequestKeys, func(q store.Queryer) error {
		return q.QueryRow(ctx, `
			select `+RecoveryPointRead+` from request_keys
			where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $4
		`, claim.Login, claim.Key, claim.Attempt, claim.CreatedAt).Scan(&recovery)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrRequestKeyTakenOver
	}
	if err != nil {
		return nil, fmt.Errorf("read the recovery point of a status change: %w", err)
	}
	return point.stored(recovery)
}

func (StatusChangePoint) Finish(ctx context.Context, tx pgx.Tx, issue model.Issue) error {
	claim, keyed := ctx.Value(RequestKeyClaimKey{}).(RequestKeyClaim)
	if !keyed {
		return nil
	}
	encoded, err := json.Marshal(issue)
	if err != nil {
		return fmt.Errorf("mark a status change finished: %w", err)
	}
	var tag pgconn.CommandTag
	err = store.AsOwner(ctx, tx, store.OwnerMaintainsRequestKeys, func(tx pgx.Tx) (err error) {
		tag, err = tx.Exec(ctx, `
			update request_keys set recovery = recovery || jsonb_build_object('`+PointFinished+`', true, '`+pointIssue+`', $4::jsonb)
			where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $5 and status is null
		`, claim.Login, claim.Key, claim.Attempt, encoded, claim.CreatedAt)
		return err
	})
	if err != nil {
		return fmt.Errorf("mark a status change finished: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrRequestKeyTakenOver
	}
	return nil
}

func (StatusChangePoint) QueueStep(
	b *store.WriteBatch, step *IssueWriteCallStep, entries []StatusChangeEntry, moved *StatusChangeMove, namedLastSeq int,
	holdsNamed bool, events *[]int64,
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
	claim := step.Claim
	store.QueueAsOwner(b, store.OwnerMaintainsRequestKeys, func(b *store.WriteBatch) {
		b.Queue("write the recovery point of a status change", `
			with named as (
				select coalesce(array_agg(id order by id), '{}') as ids from events
				where $4 and issue_key = $5 and seq > $6
			), head as (
				update request_keys set recovery = jsonb_build_object(
					'`+pointEvents+`', coalesce(recovery -> '`+pointEvents+`', '[]') || to_jsonb(named.ids))
				from named
				where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $9 and status is null
				returning named.ids
			), step as (
				insert into request_key_steps (login, idempotency_key, entry, moved)
				select $1, $2, e.entry, case when e.ord = 1 then $8::jsonb end
				from head, jsonb_array_elements($7::jsonb) with ordinality as e(entry, ord)
				order by e.ord
			)
			select ids from head
		`, claim.Login, claim.Key, claim.Attempt, holdsNamed, step.Named, namedLastSeq, encoded, encodedMove, claim.CreatedAt,
		).QueryRow(func(row pgx.Row) error {
			err := row.Scan(events)
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrRequestKeyTakenOver
			}
			return err
		})
	})
	return nil
}

const (
	RecoveryPointAbsent = `recovery is null`
)
