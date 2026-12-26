package runreport

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// ErrCancellationHeldForDowngrade leaves report custody with the downgrade drain.
var ErrCancellationHeldForDowngrade = errors.New("report downgrade preparation holds automatic report cancellation")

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

// RetireForDowngrade verifies the exact accepted receipt or confirms a retirement or seal.
func RetireForDowngrade(ctx context.Context, pool *store.Pool, client dispatch.DowngradeRunReports, launch record.ReportLaunch, obsoleteReceipt string) (*report.Receipt, error) {
	receipt, err := client.RetireReportLaunchForDowngrade(ctx, launch.Issue, launch.Run, launch.Launch, obsoleteReceipt)
	if err != nil {
		return nil, err
	}
	if receipt == nil {
		if obsoleteReceipt != "" {
			exact, err := readExactReceipt(ctx, client, launch, obsoleteReceipt)
			if err != nil {
				return nil, err
			}
			if exact.Status != report.Returned || exact.Reason == "" {
				return nil, fmt.Errorf("Dispatch did not record a return reason for obsolete receipt %s", exact.ID)
			}
		}
		if err := verifyNoAcceptedReport(ctx, client, launch); err != nil {
			return nil, err
		}
		return nil, MarkRetired(ctx, pool, launch)
	}
	if receipt.ID == "" || receipt.Status != report.Accepted || !receipt.ForLaunch(launch.Issue, launch.Run, launch.Launch, launch.Session) {
		return nil, fmt.Errorf("retire report launch %s/%d: Dispatch did not answer with the exact accepted receipt", launch.Run, launch.Launch)
	}
	if receipt.ID == obsoleteReceipt {
		return nil, fmt.Errorf("Dispatch did not return obsolete receipt %s", receipt.ID)
	}
	return readExactReceipt(ctx, client, launch, receipt.ID)
}

func readExactReceipt(ctx context.Context, client dispatch.RunReports, launch record.ReportLaunch, id string) (*report.Receipt, error) {
	exact, err := client.RunReportReceipt(ctx, launch.Issue, launch.Run, id)
	if err != nil {
		return nil, err
	}
	if exact.ID != id || !exact.ForLaunch(launch.Issue, launch.Run, launch.Launch, launch.Session) {
		return nil, fmt.Errorf("Dispatch returned a different receipt for %s", id)
	}
	return &exact, nil
}

func verifyNoAcceptedReport(ctx context.Context, client dispatch.RunReports, launch record.ReportLaunch) error {
	receipt, err := client.RunReport(ctx, launch.Issue, launch.Run)
	var missing *dispatch.Error
	if errors.As(err, &missing) && missing.Status == http.StatusNotFound && missing.Code == "RUN_REPORT_NOT_FOUND" {
		return nil
	}
	if err != nil {
		return err
	}
	if receipt.ID == "" || receipt.Issue != launch.Issue || receipt.Run != launch.Run || receipt.Launch == 0 || receipt.Session == "" {
		return errors.New("Dispatch did not identify the latest receipt for this run")
	}
	if receipt.Launch == launch.Launch {
		if receipt.Session != launch.Session {
			return errors.New("Dispatch reported a different session for this launch")
		}
		if receipt.Status != report.Applied && receipt.Status != report.Returned {
			return fmt.Errorf("retired launch still holds receipt %s in state %q", receipt.ID, receipt.Status)
		}
	}
	return nil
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
