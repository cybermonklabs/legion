//go:build testhooks

package core

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type documentsTestHooks struct {
	AdviceQueryHook func(context.Context, pgx.Tx, string) error `json:"-" dispatch:"private"`
}

func (h *documentsTestHooks) beforeAdviceQuery(ctx context.Context, tx pgx.Tx, query string) error {
	if h.AdviceQueryHook == nil {
		return nil
	}
	return h.AdviceQueryHook(ctx, tx, query)
}
