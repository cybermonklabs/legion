package issues

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	pointChanged = "changed"

	pointMoved    = "moved"
	PointFinished = "finished"
	pointIssue    = "issue"
)

func (s *Server) resumedStatusChange(ctx context.Context) (*core.StatusChangeRecovery, error) {
	claim, keyed := ctx.Value(core.RequestKeyClaimKey{}).(core.RequestKeyClaim)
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
		return nil, core.ErrRequestKeyTakenOver
	}
	if err != nil {
		return nil, fmt.Errorf("read the recovery point of a status change: %w", err)
	}
	if recovery == nil {
		return nil, nil
	}
	var point core.StatusChangeRecovery
	if err := json.Unmarshal(recovery, &point); err != nil {
		return nil, fmt.Errorf("read the recovery point of a status change: %w", err)
	}
	return &point, nil
}

func markStatusChangeFinished(ctx context.Context, tx pgx.Tx, issue model.Issue) error {
	claim, keyed := ctx.Value(core.RequestKeyClaimKey{}).(core.RequestKeyClaim)
	if !keyed {
		return nil
	}
	encoded, err := json.Marshal(issue)
	if err != nil {
		return fmt.Errorf("mark a status change finished: %w", err)
	}
	var tag pgconn.CommandTag
	if err := store.AsOwner(ctx, tx, store.OwnerMaintainsRequestKeys, func(tx pgx.Tx) (err error) {
		tag, err = tx.Exec(ctx, `
			update request_keys set recovery = recovery || jsonb_build_object('`+PointFinished+`', true, '`+pointIssue+`', $4::jsonb)
			where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $5 and status is null
		`, claim.Login, claim.Key, claim.Attempt, encoded, claim.CreatedAt)
		return err
	}); err != nil {
		return fmt.Errorf("mark a status change finished: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return core.ErrRequestKeyTakenOver
	}
	return nil
}

func (s *Server) ReplayStatusChange(w http.ResponseWriter, r *http.Request, point core.StatusChangeRecovery, _ []byte) {
	if point.Issue == nil {
		s.WriteStatusChangeRefusal(w, r, errors.New("the recovery point of a finished status change holds no answer's issue"), point.Changed)
		return
	}
	s.WriteStatusChangeAnswer(w, r, core.StatusChangeAnswer{Issue: *point.Issue, Changed: point.Changed})
}
