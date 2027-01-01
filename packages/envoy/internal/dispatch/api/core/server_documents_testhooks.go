//go:build testhooks

package core

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type documentsTestHooks struct {
	BeforeTreeStore func()                                      `json:"-" dispatch:"private"`
	AdviceQueryHook func(context.Context, pgx.Tx, string) error `json:"-" dispatch:"private"`
}

func (h *documentsTestHooks) BeforeTreeStoreForAPI() (hold func()) {
	if h.BeforeTreeStore == nil {
		return func() {}
	}
	return h.BeforeTreeStore
}

func (h *documentsTestHooks) BeforeAdviceQuery(ctx context.Context, tx pgx.Tx, query string) error {
	if h.AdviceQueryHook == nil {
		return nil
	}
	return h.AdviceQueryHook(ctx, tx, query)
}
