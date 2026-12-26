package dispatch

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

type RunReports interface {
	BindReportLaunch(context.Context, string, string, uint64, report.Binding) error
	RetireReportLaunch(context.Context, string, string, uint64) (report.Retirement, error)
	CancelReportLaunch(context.Context, string, string, uint64) error
	RunReport(context.Context, string, string) (report.Receipt, error)
	RunReportReceipt(context.Context, string, string, string) (report.Receipt, error)
	SubmitRunReport(context.Context, string, string, report.Submission) (report.Receipt, error)
	ApplyRunReport(context.Context, string, string, string) error
	ReturnRunReport(context.Context, string, string, string, string) error
}

type DowngradeRunReports interface {
	RunReports
	RetireReportLaunchForDowngrade(context.Context, string, string, uint64, string) (*report.Receipt, error)
}

func workflowRunPath(issue, run string) string {
	return "/api/v2/issues/" + url.PathEscape(issue) + "/runs/" + url.PathEscape(run)
}

func workflowLaunchPath(issue, run string, launch uint64) string {
	return workflowRunPath(issue, run) + "/launches/" + strconv.FormatUint(launch, 10)
}

func (c *HTTPClient) BindReportLaunch(ctx context.Context, issue, run string, launch uint64, write report.Binding) error {
	return c.request(ctx, http.MethodPut, workflowLaunchPath(issue, run, launch), write, nil)
}

func (c *HTTPClient) RetireReportLaunch(ctx context.Context, issue, run string, launch uint64) (report.Retirement, error) {
	var retired report.Retirement
	err := c.request(ctx, http.MethodDelete, workflowLaunchPath(issue, run, launch), nil, &retired)
	return retired, err
}

// RetireReportLaunchForDowngrade accepts only an explicit retirement or a standing receipt.
func (c *HTTPClient) RetireReportLaunchForDowngrade(ctx context.Context, issue, run string, launch uint64, obsoleteReceipt string) (*report.Receipt, error) {
	var answer struct {
		Retired bool            `json:"retired"`
		Receipt *report.Receipt `json:"receipt"`
	}
	query := url.Values{"downgrade": {"true"}}
	if obsoleteReceipt != "" {
		query.Set("obsolete_receipt", obsoleteReceipt)
	}
	if err := c.request(ctx, http.MethodDelete, workflowLaunchPath(issue, run, launch)+"?"+query.Encode(), nil, &answer); err != nil {
		return nil, err
	}
	switch {
	case answer.Retired && answer.Receipt == nil:
		return nil, nil
	case !answer.Retired && answer.Receipt != nil:
		return answer.Receipt, nil
	default:
		return nil, fmt.Errorf("Dispatch did not confirm retirement of report launch %s/%d or return its receipt", run, launch)
	}
}

func (c *HTTPClient) CancelReportLaunch(ctx context.Context, issue, run string, launch uint64) error {
	return c.request(ctx, http.MethodDelete, workflowLaunchPath(issue, run, launch)+"?cancel=true", nil, nil)
}

func (c *HTTPClient) RunReport(ctx context.Context, issue, run string) (report.Receipt, error) {
	var receipt report.Receipt
	err := c.request(ctx, http.MethodGet, workflowRunPath(issue, run)+"/report", nil, &receipt)
	return receipt, err
}

func (c *HTTPClient) RunReportReceipt(ctx context.Context, issue, run, id string) (report.Receipt, error) {
	var receipt report.Receipt
	err := c.request(ctx, http.MethodGet, workflowRunPath(issue, run)+"/reports/"+url.PathEscape(id), nil, &receipt)
	return receipt, err
}

func (c *HTTPClient) SubmitRunReport(ctx context.Context, issue, run string, write report.Submission) (report.Receipt, error) {
	var receipt report.Receipt
	err := c.request(ctx, http.MethodPut, workflowRunPath(issue, run)+"/report", write, &receipt)
	return receipt, err
}

func (c *HTTPClient) ApplyRunReport(ctx context.Context, issue, run, receipt string) error {
	return c.request(ctx, http.MethodPut, workflowRunPath(issue, run)+"/report-applications/"+url.PathEscape(receipt), struct{}{}, nil)
}

func (c *HTTPClient) ReturnRunReport(ctx context.Context, issue, run, receipt, reason string) error {
	body := struct {
		Reason string `json:"reason"`
	}{Reason: reason}
	return c.request(ctx, http.MethodPut, workflowRunPath(issue, run)+"/report-returns/"+url.PathEscape(receipt), body, nil)
}
