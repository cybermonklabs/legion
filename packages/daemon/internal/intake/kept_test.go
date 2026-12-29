package intake

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type applyFuncHandler func(ctx context.Context, tx pgx.Tx, fact Fact) (Result, error)

func (h applyFuncHandler) Apply(ctx context.Context, tx pgx.Tx, fact Fact) (Result, error) {
	return h(ctx, tx, fact)
}
