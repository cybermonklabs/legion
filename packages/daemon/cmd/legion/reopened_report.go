package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cipherclient"
	"github.com/google/uuid"
	"github.com/spf13/cobra"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	legionclaim "github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/clicmd"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/redact"
	"github.com/cybermonklabs/legion/packages/daemon/internal/reopenreport"
)

func newReopenedReportCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "reopened-report --config <controller.yaml> --issue <KEY>...",
		Short: "report, for each issue the controller reopened, whether its owner wrote checks or withdrew the request before the change ended",
		Args:  clicmd.NoArguments,
	}
	configPath := cmd.Flags().String("config", "", "path to the operator-side controller.yaml, whose Dispatch credential the report reads with (required)")
	issues := cmd.Flags().StringArray("issue", nil, "an issue the controller reopened (repeat it for each issue, at least one)")
	cmd.RunE = clicmd.Runs(func(ctx context.Context, _ []string) int {
		if *configPath == "" {
			return clicmd.Refuse(cmd, "--config is required")
		}
		if len(*issues) == 0 {
			return clicmd.Refuse(cmd, "--issue is required: name each issue the controller reopened")
		}
		for _, key := range *issues {
			if !legionclaim.IsIssueKey(key) {
				return clicmd.Refuse(cmd, "--issue %q is no issue key", key)
			}
		}
		return runReopenedReport(ctx, *configPath, *issues, os.Getenv, stdout, stderr)
	})
	return cmd
}

func runReopenedReport(ctx context.Context, configPath string, issues []string, getenv func(string) string, stdout, stderr io.Writer) int {
	reader, err := reopenedReportReader(configPath, getenv)
	if err != nil {
		redact.PrintRefusal(stderr, "legion reopened-report", err)
		writeUnknownReopenedReport(stdout, "config")
		return 1
	}
	rows := make([]reopenreport.Row, 0, len(issues))
	for _, key := range issues {
		rows = append(rows, reopenreport.Read(ctx, reader, key))
	}
	writeReopenedReport(stdout, rows)
	for _, row := range rows {
		if row.Category == reopenreport.NotAssessable {
			return 1
		}
	}
	return 0
}

func reopenedReportReader(configPath string, getenv func(string) string) (*dispatch.HTTPClient, error) {
	cfg, err := clicmd.LoadControllerConfig(configPath, "")
	if err != nil {
		return nil, err
	}
	switch {
	case cfg.DispatchURL == "":
		return nil, errors.New("the controller configuration names no dispatch_url: the report reads each issue's Dispatch log")
	case cfg.DispatchTokenBroker:
		client, err := reopenedReportBroker(getenv)
		if err != nil {
			return nil, err
		}
		return dispatch.New(cfg.DispatchURL, api.DaemonAPIVersion(), cipherclient.NewTokenTransport(client, nil)), nil
	case cfg.DispatchTokenFile != "":
		token, err := config.ReadSecretPointer("dispatch_token_file", cfg.DispatchTokenFile)
		if err != nil {
			return nil, err
		}
		return dispatch.New(cfg.DispatchURL, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil)), nil
	}
	return nil, errors.New("dispatch_url is configured with no Dispatch credential: set dispatch_token_file, or dispatch_token_broker: true where this machine proves an identity of its own")
}

func reopenedReportBroker(getenv func(string) string) (*cipherclient.Client, error) {
	trade, err := clicmd.MachineBrokerTrade(getenv, "legion-reopened-report-"+uuid.NewString(),
		"the report trades this machine's own identity", "the report's")
	if err != nil {
		return nil, err
	}
	return trade.Client, nil
}

func writeReopenedReport(w io.Writer, rows []reopenreport.Row) {
	for _, row := range rows {
		writeReopenedRow(w, row)
	}
	assessed := 0
	for _, total := range reopenreport.Totals(rows) {
		fmt.Fprintf(w, "total %s %d", total.Category, len(total.Issues))
		for _, key := range total.Issues {
			fmt.Fprintf(w, " %s", key)
		}
		fmt.Fprintln(w)
		if total.Category.Assessed() {
			assessed += len(total.Issues)
		}
	}
	fmt.Fprintf(w, "assessed %d\n", assessed)
}

func writeReopenedRow(w io.Writer, row reopenreport.Row) {
	key := row.Issue
	fmt.Fprintf(w, "row %s %s\n", key, row.Category)
	if row.Start != nil {
		fmt.Fprintf(w, "start %s seq=%d at=%s\n", key, row.Start.Seq, reportTime(row.Start.At))
	} else {
		_, _ = fmt.Fprintf(w, "start %s %s\n", key, clicmd.UnknownCount)
	}
	if row.Change != 0 {
		fmt.Fprintf(w, "change %s %d\n", key, row.Change)
	} else {
		_, _ = fmt.Fprintf(w, "change %s %s\n", key, clicmd.UnknownCount)
	}
	switch {
	case row.End != nil && row.End.PullRequest != 0:
		fmt.Fprintf(w, "end %s merged pull_request=%d at=%s\n", key, row.End.PullRequest, reportTime(row.End.At))
	case row.End != nil:
		fmt.Fprintf(w, "end %s no_pull_request at=%s\n", key, reportTime(row.End.At))
	case row.Category == reopenreport.Pending:
		fmt.Fprintf(w, "end %s open\n", key)
	default:
		_, _ = fmt.Fprintf(w, "end %s %s\n", key, clicmd.UnknownCount)
	}
	for _, version := range row.Versions {
		checks := make([]string, 0, len(version.Checks))
		for _, check := range version.Checks {
			checks = append(checks, strconv.Quote(check.ID)+":"+check.Change)
		}
		changed := strings.Join(checks, ",")
		if changed == "" {
			changed = "none"
		}
		fmt.Fprintf(w, "version %s number=%d actor=%s at=%s checks=%s\n", key, version.Number, strconv.Quote(version.Actor.Name()), reportTime(version.At), changed)
	}
	if withdrawal := row.Withdrawal; withdrawal != nil {
		fmt.Fprintf(w, "withdrawal %s request=%d at=%s reason=%s\n", key, withdrawal.Request, reportTime(withdrawal.At), strconv.Quote(withdrawal.Reason))
	}
	for _, unread := range row.Unread {
		fmt.Fprintf(w, "unread %s %s\n", key, strconv.Quote(redact.URLCredentials(unread)))
	}
}

func writeUnknownReopenedReport(w io.Writer, code string) {
	fmt.Fprintf(w, "unknown %s\n", code)
	for _, category := range reopenreport.Categories {
		_, _ = fmt.Fprintf(w, "total %s %s\n", category, clicmd.UnknownCount)
	}
	_, _ = fmt.Fprintf(w, "assessed %s\n", clicmd.UnknownCount)
}

func reportTime(at time.Time) string {
	return at.UTC().Format(time.RFC3339Nano)
}
