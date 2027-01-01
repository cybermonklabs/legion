package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

func (e *Engine) holdBegan(ctx context.Context, tx pgx.Tx, key string, left phase.Phase) error {
	if left == phase.Held {
		return nil
	}
	return e.store.MarkHoldBegan(ctx, tx, key, e.now())
}
