package runreport

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func Retire(ctx context.Context, pool *store.Pool, client dispatch.RunReports, launch record.ReportLaunch) (*report.Receipt, error) {
	retired, err := client.RetireReportLaunch(ctx, launch.Issue, launch.Run, launch.Launch)
	if err != nil {
		return nil, err
	}
	if receipt := retired.Receipt; receipt != nil {
		if !receipt.ForLaunch(launch.Issue, launch.Run, launch.Launch, launch.Session) {
			return nil, fmt.Errorf("retire report launch %s/%d: Dispatch answered for another launch", launch.Run, launch.Launch)
		}
		switch receipt.Status {
		case report.Accepted:
			return receipt, nil
		case report.Applied:
		default:
			return nil, fmt.Errorf("retire report launch %s/%d: Dispatch answered with receipt status %q", launch.Run, launch.Launch, receipt.Status)
		}
	}
	return nil, MarkRetired(ctx, pool, launch)
}

func Cancel(ctx context.Context, pool *store.Pool, client dispatch.RunReports, launch record.ReportLaunch) error {
	if err := client.CancelReportLaunch(ctx, launch.Issue, launch.Run, launch.Launch); err != nil &&
		(!dispatch.Missing(err) || dispatch.NoRoute(err)) {
		return err
	}
	return MarkRetired(ctx, pool, launch)
}

func MarkRetired(ctx context.Context, pool *store.Pool, launch record.ReportLaunch) error {
	return store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.SetReportLaunchRetired(ctx, tx, launch)
	})
}
