package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

const (
	recoveryPointAbsent   = `recovery is null`
	recoveryPointStored   = `recovery is not null`
	recoveryPointFinished = `coalesce((recovery->>'` + core.PointFinished + `')::boolean, false)`
	recoveryPointAdmits   = `request_keys.recovery->>'admission_issue'`
)

func (s *server) keptRecovery(ctx context.Context, route core.KeyedRoute, login, key string) (json.RawMessage, error) {
	return s.readRecovery(ctx, route, `login = $1 and idempotency_key = $2`, login, key)
}

func (s *server) claimRecovery(ctx context.Context, route core.KeyedRoute, claim core.RequestKeyClaim) (json.RawMessage, error) {
	return s.readRecovery(ctx, route, `login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $4`,
		claim.Login, claim.Key, claim.Attempt, claim.CreatedAt)
}

func (s *server) readRecovery(ctx context.Context, route core.KeyedRoute, held string, args ...any) (recovery json.RawMessage, err error) {
	if route.Refuse == nil {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), core.KeyedBookkeeping)
	defer cancel()
	err = s.Deps.Store.Pool.QueryRow(ctx, `select `+core.RecoveryPointRead+` from request_keys where `+held, args...).Scan(&recovery)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("read the recovery point of an idempotency key: %w", err)
	}
	return recovery, nil
}
