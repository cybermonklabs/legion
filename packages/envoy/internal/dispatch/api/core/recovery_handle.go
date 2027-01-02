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
		point, err := handle.Decode(recovery)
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
			s.ReplayStoredAnswer(w, r, keyedByMounted(r), held, false)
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
	point, unread := RecoveryHandle[T]{}.Stored(recovery)
	if unread != nil {
		err = unread
	}
	route.Refuse(w, r, err, point)
}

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
	return point.Stored(recovery)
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
