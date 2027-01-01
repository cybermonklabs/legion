package conversations

import (
	"context"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func agentMessageReplay(s *core.Server) core.KeyedReplay {
	return core.ReplayRecovered(s, (&Server{Server: s}).replayAgentMessage)
}
func broadcastReplay(s *core.Server) core.KeyedReplay {
	return core.ReplayRecovered(s, (&Server{Server: s}).replayBroadcast)
}
func issueMessageReplay(s *core.Server) core.KeyedReplay {
	return core.ReplayRecovered(s, (&Server{Server: s}).replayIssueMessage)
}

// HoldRequestKeyUntilBound keeps another attempt under the request's key from taking it over until tx ends. It is for a write that
// binds its recovery point after other rows: the key takes its projects from the rows that the point names.
func HoldRequestKeyUntilBound(ctx context.Context, tx pgx.Tx) error {
	claim, keyed := ctx.Value(core.RequestKeyClaimKey{}).(core.RequestKeyClaim)
	if !keyed {
		return nil
	}
	var tag pgconn.CommandTag
	if err := store.AsOwner(ctx, tx, store.OwnerMaintainsRequestKeys, func(tx pgx.Tx) (err error) {
		tag, err = store.ExecLockWaitTag(ctx, tx, `
			select 1 from request_keys
			where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $4 and status is null and recovery is null
			for no key update
		`, claim.Login, claim.Key, claim.Attempt, claim.CreatedAt)
		return err
	}); err != nil {
		return fmt.Errorf("hold an idempotency key: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return core.ErrRequestKeyTakenOver
	}
	return nil
}
