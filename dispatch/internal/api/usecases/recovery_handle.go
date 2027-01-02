package usecases

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

const (
	recoveryPointFinished = `coalesce((recovery->>'` + core.PointFinished + `')::boolean, false)`
)

func (s *Server) keptRecovery(ctx context.Context, route core.KeyedRoute, login, key string) (json.RawMessage, error) {
	return s.readRecovery(ctx, route, `login = $1 and idempotency_key = $2`, login, key)
}

func (s *Server) claimRecovery(ctx context.Context, route core.KeyedRoute, claim core.RequestKeyClaim) (json.RawMessage, error) {
	return s.readRecovery(ctx, route, `login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $4`,
		claim.Login, claim.Key, claim.Attempt, claim.CreatedAt)
}

func (s *Server) readRecovery(ctx context.Context, route core.KeyedRoute, held string, args ...any) (recovery json.RawMessage, err error) {
	if route.Refuse == nil {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), core.KeyedBookkeeping)
	defer cancel()
	err = store.AsOwnerIn(ctx, s.Deps.Store.Pool, store.OwnerMaintainsRequestKeys, func(q store.Queryer) error {
		return q.QueryRow(ctx, `select `+core.RecoveryPointRead+` from request_keys where `+held, args...).Scan(&recovery)
	})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("read the recovery point of an idempotency key: %w", err)
	}
	return recovery, nil
}
