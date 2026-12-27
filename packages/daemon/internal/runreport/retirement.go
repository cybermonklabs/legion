package runreport

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// ErrCancellationHeldForDowngrade leaves report custody with the downgrade drain.
var ErrCancellationHeldForDowngrade = errors.New("report downgrade preparation holds automatic report cancellation")

// Retire decides remote custody without releasing the daemon's local binding.
func Retire(ctx context.Context, client dispatch.RunReports, launch record.ReportLaunch) (*report.Receipt, error) {
	retired, err := client.RetireReportLaunch(ctx, launch.Issue, launch.Run, launch.Launch)
	if err != nil {
		return nil, err
	}
	if receipt := retired.Receipt; receipt != nil {
		if retired.Retired || retired.ReturnChecked || retired.ReturnedReceipt != nil {
			return nil, errors.New("Dispatch answered with both a standing receipt and a completed retirement")
		}
		if !receipt.ForLaunch(launch.Issue, launch.Run, launch.Launch, launch.Session) {
			return nil, fmt.Errorf("retire report launch %s/%d: Dispatch answered for another launch", launch.Run, launch.Launch)
		}
		switch receipt.Status {
		case report.Accepted:
			return receipt, nil
		case report.Applied:
			return nil, nil
		default:
			return nil, fmt.Errorf("retire report launch %s/%d: Dispatch answered with receipt status %q", launch.Run, launch.Launch, receipt.Status)
		}
	}
	return retirementReturn(ctx, client, launch, retired)
}

// RetireForDowngrade reports whether Dispatch retired or sealed the launch.
// A receipt can be held by Dispatch or returned before the remote retirement.
func RetireForDowngrade(ctx context.Context, client dispatch.DowngradeRunReports, launch record.ReportLaunch, obsoleteReceipt string) (*report.Receipt, bool, error) {
	answer, err := client.RetireReportLaunchForDowngrade(ctx, launch.Issue, launch.Run, launch.Launch, obsoleteReceipt)
	if err != nil {
		return nil, false, err
	}
	if receipt := answer.Receipt; receipt != nil {
		if answer.Retired || answer.ReturnChecked || answer.ReturnedReceipt != nil ||
			receipt.Status != report.Accepted || !receipt.ForLaunch(launch.Issue, launch.Run, launch.Launch, launch.Session) {
			return nil, false, fmt.Errorf("retire report launch %s/%d: Dispatch did not answer with the exact accepted receipt", launch.Run, launch.Launch)
		}
		if receipt.ID == obsoleteReceipt {
			return nil, false, fmt.Errorf("Dispatch did not return obsolete receipt %s", receipt.ID)
		}
		exact, err := readExactReceipt(ctx, client, launch, receipt.ID)
		return exact, false, err
	}
	if !answer.Retired {
		return nil, false, fmt.Errorf("Dispatch did not confirm retirement of report launch %s/%d", launch.Run, launch.Launch)
	}
	returned, err := retirementReturn(ctx, client, launch, answer)
	if err != nil {
		return nil, false, err
	}
	if obsoleteReceipt != "" && (!answer.ReturnChecked || returned == nil || returned.ID != obsoleteReceipt) {
		exact, err := readExactReceipt(ctx, client, launch, obsoleteReceipt)
		if err != nil {
			return nil, false, err
		}
		if exact.Status != report.Returned || strings.TrimSpace(exact.Reason) == "" {
			return nil, false, fmt.Errorf("Dispatch did not record a return reason for obsolete receipt %s", exact.ID)
		}
	}
	return returned, true, nil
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

func retirementReturn(ctx context.Context, client dispatch.RunReports, launch record.ReportLaunch, answer report.Retirement) (*report.Receipt, error) {
	if receipt := answer.ReturnedReceipt; receipt != nil {
		if !answer.ReturnChecked || !receipt.ForLaunch(launch.Issue, launch.Run, launch.Launch, launch.Session) ||
			receipt.Status != report.Returned || strings.TrimSpace(receipt.Reason) == "" {
			return nil, errors.New("Dispatch did not identify the exact returned report")
		}
		return receipt, nil
	}
	if answer.ReturnChecked {
		return nil, nil
	}
	// Older Dispatch versions exclude returns from the retirement response. Only
	// read after retirement: the exact launch can no longer accept or change a report.
	receipt, err := client.RunReport(ctx, launch.Issue, launch.Run)
	var missing *dispatch.Error
	if errors.As(err, &missing) && missing.Status == http.StatusNotFound && missing.Code == "RUN_REPORT_NOT_FOUND" {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if receipt.ID == "" || receipt.Issue != launch.Issue || receipt.Run != launch.Run || receipt.Launch == 0 || receipt.Session == "" {
		return nil, errors.New("Dispatch did not identify the latest receipt for this run")
	}
	switch receipt.Status {
	case report.Accepted, report.Applied, report.Returned:
	default:
		return nil, fmt.Errorf("Dispatch reported unknown receipt status %q", receipt.Status)
	}
	if receipt.Launch > launch.Launch {
		return nil, fmt.Errorf("Dispatch cannot verify the return of launch %s/%d from the newer receipt %s", launch.Run, launch.Launch, receipt.ID)
	}
	if receipt.Launch < launch.Launch {
		return nil, nil
	}
	if receipt.Session != launch.Session {
		return nil, errors.New("Dispatch reported a different session for this launch")
	}
	switch {
	case receipt.Status == report.Applied:
		return nil, nil
	case receipt.Status == report.Returned && strings.TrimSpace(receipt.Reason) != "":
		return &receipt, nil
	default:
		return nil, fmt.Errorf("retired launch still holds receipt %s without a final disposition and reason", receipt.ID)
	}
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
