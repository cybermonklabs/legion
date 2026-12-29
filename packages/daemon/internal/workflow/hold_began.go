package workflow

import (
	"context"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/jackc/pgx/v5"
)

func (e *Engine) holdBegan(ctx context.Context, tx pgx.Tx, key string, left phase.Phase) error {
	if left == phase.Held {
		return nil
	}
	return e.store.MarkHoldBegan(ctx, tx, key, e.now())
}
