package api

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func givenReportLaunchForTest(ctx context.Context, h *harness, run string) (record.ReportLaunch, bool, error) {
	var launch record.ReportLaunch
	var found bool
	err := store.TransactWith(ctx, h.store.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		launch, found, err = record.GivenReportLaunch(ctx, tx, run)
		return err
	})
	return launch, found, err
}
