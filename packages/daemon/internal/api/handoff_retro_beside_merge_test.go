package api

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func runRetroRow(t *testing.T, h *harness, key string, run uint64) record.RunRetro {
	t.Helper()
	var row *record.RunRetro
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		row, err = record.NewStore().RunRetro(ctx, tx, key, run)
		return err
	}); err != nil {
		t.Fatalf("read the record of %s run %d: %v", key, run, err)
	}
	if row == nil {
		t.Fatalf("the record holds no row of %s run %d", key, run)
	}
	return *row
}
