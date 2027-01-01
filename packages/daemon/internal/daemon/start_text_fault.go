package daemon

import (
	"context"
	"os"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

var faultNames = []string{"no-order", "no-lock", "fence-drops-news", "start-lifts-stop", "setting-alone", "typed-empty", "typed-without-news", "asks-no-claim", "first-start-composes", "cut-start-drops-news"}

func startTextFault(name string) bool { return os.Getenv("START_TEXT_FAULT") == name }

func faultScoped(ctx context.Context, pool store.TxPool, what string, scope treelock.Scope, write func(context.Context, pgx.Tx) error) error {
	if startTextFault("no-lock") {
		return store.TransactWith(ctx, pool, pgx.TxOptions{}, write)
	}
	return store.TransactScoped(ctx, pool, what, scope, write)
}
