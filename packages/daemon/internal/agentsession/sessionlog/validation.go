package sessionlog

import (
	"context"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

func sessionBlocked(ctx context.Context, tx pg.Tx, sid uuid.UUID) (bool, error) {
	var blocked bool
	err := tx.QueryRow(ctx, pg.Read(`select public.agentsession_blocked($1)`, sid)).Scan(&blocked)
	return blocked, err
}
