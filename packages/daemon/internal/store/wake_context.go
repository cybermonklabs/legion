package store

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

type WakeContext struct {
	ID        int64
	Claim     claim.Token
	Issue     string
	Role      claim.Role
	WakeKind  string
	EventID   string
	Content   string
	Recovery  json.RawMessage
	CreatedAt time.Time
}

func PutWakeContext(ctx context.Context, pool *Pool, row WakeContext) error {
	return Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		var createdAt any
		if !row.CreatedAt.IsZero() {
			createdAt = row.CreatedAt
		}
		inserted, err := tx.Exec(ctx, `insert into wake_contexts
			(id, claim_token, issue, role, wake_kind, event_id, content, recovery, created_at)
			values ($1, $2, $3, $4, $5, $6, $7, $8, coalesce($9, now())) on conflict (id) do nothing`,
			row.ID, string(row.Claim), row.Issue, string(row.Role), row.WakeKind, row.EventID, row.Content, row.Recovery, createdAt)
		if err != nil {
			return fmt.Errorf("persist wake context %d: %w", row.ID, err)
		}
		if inserted.RowsAffected() != 0 {
			log := scopeLog(ctx)
			OnCommit(ctx, func() {
				log.Info("store: saved a wake context", "issue", row.Issue, "role", row.Role,
					"wakeKind", row.WakeKind, "contextId", row.ID, "eventId", row.EventID, "eventIdAbsent", row.EventID == "")
			})
		}
		return nil
	})
}

const wakeContextColumns = `id, claim_token, issue, role, wake_kind, event_id, content, recovery, created_at`

func ReadWakeContexts(ctx context.Context, pool *Pool, token claim.Token) ([]WakeContext, error) {
	return ReadOnly(ctx, pool, "read unsaved wake contexts", func(ctx context.Context, tx pgx.Tx) ([]WakeContext, error) {
		rows, err := tx.Query(ctx, `select `+wakeContextColumns+` from wake_contexts
			where claim_token = $1 and saved_at is null order by id`, string(token))
		if err != nil {
			return nil, fmt.Errorf("read unsaved wake contexts: %w", err)
		}
		return pgx.CollectRows(rows, pgx.RowToStructByPos[WakeContext])
	})
}

func SaveWakeContexts(ctx context.Context, pool *Pool, token claim.Token, ids []int64) ([]WakeContext, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var saved []WakeContext
	err := Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		// The row remains a tombstone while a leased start can retry after its host saved it.
		rows, err := tx.Query(ctx, `with saved as (
			update wake_contexts set saved_at = now()
			where claim_token = $1 and id = any($2::bigint[]) and saved_at is null
			returning `+wakeContextColumns+`)
			select `+wakeContextColumns+` from saved order by id`, string(token), ids)
		if err != nil {
			return fmt.Errorf("acknowledge saved wake contexts: %w", err)
		}
		saved, err = pgx.CollectRows(rows, pgx.RowToStructByPos[WakeContext])
		return err
	})
	return saved, err
}
