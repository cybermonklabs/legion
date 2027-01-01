package conversations

import (
	"context"
	"fmt"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/jackc/pgx/v5"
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
	tag, err := store.ExecLockWaitTag(ctx, tx, `
		select 1 from request_keys
		where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $4 and status is null and recovery is null
		for no key update
	`, claim.Login, claim.Key, claim.Attempt, claim.CreatedAt)
	if err != nil {
		return fmt.Errorf("hold an idempotency key: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return core.ErrRequestKeyTakenOver
	}
	return nil
}
