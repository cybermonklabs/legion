//go:build testhooks

package storetest

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

func setViewer(ctx context.Context, tx pgx.Tx, viewer store.Viewer) error {
	return store.SetViewer(ctx, tx, viewer)
}
