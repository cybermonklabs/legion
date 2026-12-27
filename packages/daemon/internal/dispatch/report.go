package dispatch

import (
	"context"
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
	RetireReportLaunchForDowngrade(context.Context, string, string, uint64, string) (report.Retirement, error)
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

func (c *HTTPClient) RetireReportLaunchForDowngrade(ctx context.Context, issue, run string, launch uint64, obsoleteReceipt string) (report.Retirement, error) {
	var answer report.Retirement
	query := url.Values{"downgrade": {"true"}}
	if obsoleteReceipt != "" {
		query.Set("obsolete_receipt", obsoleteReceipt)
	}
	err := c.request(ctx, http.MethodDelete, workflowLaunchPath(issue, run, launch)+"?"+query.Encode(), nil, &answer)
	return answer, err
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
