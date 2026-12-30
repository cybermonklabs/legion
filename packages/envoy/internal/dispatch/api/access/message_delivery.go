package access

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func lockWithdrawnMessages(ctx context.Context, tx pgx.Tx, ids []string) error {
	return store.ExecLockWait(ctx, tx, `select id from messages where id = any($1::uuid[]) order by id for no key update`, ids)
}
