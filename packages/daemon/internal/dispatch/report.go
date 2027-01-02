package dispatch

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

type RunReports interface {
	BindReportLaunch(context.Context, string, string, uint64, report.Binding) error
	RetireReportLaunch(context.Context, string, string, uint64) (report.Retirement, error)
	SealReportLaunch(context.Context, string, string, uint64) (report.Retirement, error)
	CancelReportLaunch(context.Context, string, string, uint64) error
	RunReport(context.Context, string, string) (report.Receipt, error)
	RunReportReceipt(context.Context, string, string, string) (report.Receipt, error)
	SubmitRunReport(context.Context, string, string, report.Submission) (report.Receipt, error)
	ApplyRunReport(context.Context, string, string, string) error
	ReturnRunReport(context.Context, string, string, string, string) error
}

func workflowRunPath(issue, run string) string {
	return "/api/v2/issues/" + url.PathEscape(issue) + "/runs/" + url.PathEscape(run)
}

const durableReportRoute = internalPrefix + "/issues/{key}/runs/{run}/reports"
const durableReportLaunchQuery = "?report_write_route=" + report.DurableWriteRoute

func (c *HTTPClient) requireDurableReportRoute(ctx context.Context) error {
	var catalogue struct {
		Paths map[string]struct {
			Post *struct{} `json:"post"`
		} `json:"paths"`
	}
	var unchanged http.Header
	read := c.durableCatalogue.Load()
	if read != nil {
		unchanged = http.Header{"If-None-Match": {*read}}
	}
	header, err := c.exchangeWithHeaders(ctx, c.httpClient, http.MethodGet, internalPrefix+"/openapi", "", nil, &catalogue, unchanged)
	var answer *Error
	if read != nil && errors.As(err, &answer) && answer.Status == http.StatusNotModified {
		return nil
	}
	if err != nil {
		return fmt.Errorf("could not confirm Dispatch supports durable run reports: %v", err)
	}
	if catalogue.Paths[durableReportRoute].Post == nil {
		return errors.New("Dispatch does not advertise durable run reports")
	}
	if tag := header.Get("ETag"); tag != "" {
		c.durableCatalogue.Store(&tag)
	}
	return nil
}

func (c *HTTPClient) BindReportLaunch(ctx context.Context, issue, run string, launch uint64, write report.Binding) error {
	if err := c.requireDurableReportRoute(ctx); err != nil {
		return err
	}
	path := internalLaunchPath(issue, run, launch) + durableReportLaunchQuery
	err := c.request(ctx, http.MethodPut, path, write, nil)
	if NoRoute(err) {
		return fmt.Errorf("Dispatch could not confirm the durable report binding: %v", err)
	}
	return err
}

func (c *HTTPClient) RetireReportLaunch(ctx context.Context, issue, run string, launch uint64) (report.Retirement, error) {
	var retired report.Retirement
	err := c.endLaunch(ctx, issue, run, launch, report.LaunchStop{State: report.LaunchRetired}, &retired)
	return retired, err
}

// SealReportLaunch accounts for a launch number that Dispatch never got, so that it can confirm a later one.
// Dispatch retires a launch that it does hold here, even over an applied report: call RetireReportLaunch first.
func (c *HTTPClient) SealReportLaunch(ctx context.Context, issue, run string, launch uint64) (report.Retirement, error) {
	var sealed report.Retirement
	err := c.endLaunch(ctx, issue, run, launch, report.LaunchStop{State: report.LaunchSealed}, &sealed)
	return sealed, err
}

func (c *HTTPClient) CancelReportLaunch(ctx context.Context, issue, run string, launch uint64) error {
	return c.endLaunch(ctx, issue, run, launch, report.LaunchStop{State: report.LaunchCancelled}, nil)
}

func (c *HTTPClient) endLaunch(ctx context.Context, issue, run string, launch uint64, stop report.LaunchStop, into any) error {
	return c.request(ctx, http.MethodPost, internalLaunchPath(issue, run, launch)+"/end", stop, into)
}

func (c *HTTPClient) RunReport(ctx context.Context, issue, run string) (report.Receipt, error) {
	return c.RunReportReceipt(ctx, issue, run, "latest")
}

func (c *HTTPClient) RunReportReceipt(ctx context.Context, issue, run, id string) (report.Receipt, error) {
	var receipt report.Receipt
	err := c.request(ctx, http.MethodGet, internalRunPath(issue, run)+"/reports/"+url.PathEscape(id), nil, &receipt)
	return receipt, err
}

func (c *HTTPClient) SubmitRunReport(ctx context.Context, issue, run string, write report.Submission) (report.Receipt, error) {
	var receipt report.Receipt
	key, err := ForwardReportKey(issue, run, write)
	if err != nil {
		return receipt, err
	}
	err = c.requestKeyed(ctx, http.MethodPost, internalRunPath(issue, run)+"/reports", key, write, &receipt)
	return receipt, err
}

// ReportAnswer is Dispatch's whole answer to a report or a wait, of any status.
// Echoed says that the answer names exactly the key of the request: without it, a proxy can have answered.
type ReportAnswer struct {
	Status           int
	Body             []byte
	Echoed, Replayed bool
}

// SubmitRunReportBody sends the body of a report byte for byte, and adds nothing to it.
// An error means that no whole answer came: each status of an answer is the caller's to judge.
func (c *HTTPClient) SubmitRunReportBody(ctx context.Context, issue, run, key string, body []byte) (ReportAnswer, error) {
	return c.sendBody(ctx, http.MethodPost, internalRunPath(issue, run)+"/reports", key, body)
}

func (c *HTTPClient) sendBody(ctx context.Context, method, path, key string, body []byte) (ReportAnswer, error) {
	bounded, cancel := c.bounded(ctx, method, path)
	defer cancel()
	response, err := c.open(bounded, c.readBack, method, path, key, body, nil)
	if err != nil {
		return ReportAnswer{}, err
	}
	defer response.Body.Close()
	payload, err := io.ReadAll(response.Body)
	if err != nil {
		return ReportAnswer{}, c.unreadAnswer(method, path, err)
	}
	answer := ReportAnswer{Status: response.StatusCode, Body: payload}
	answer.Echoed, answer.Replayed = keyedHeaders(response, key)
	return answer, nil
}

// ForwardReportKey is the key of a report that the daemon sends for a worker. It covers the address that daemons sent
// the report to before /api/internal, so a report that got no answer there keeps its key.
func ForwardReportKey(issue, run string, write report.Submission) (string, error) {
	path := workflowRunPath(issue, run) + "/reports"
	payload, err := json.Marshal(write)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(append([]byte(path+"\n"), payload...))
	return fmt.Sprintf("forward-report-%x", digest), nil
}

func (c *HTTPClient) ApplyRunReport(ctx context.Context, issue, run, receipt string) error {
	return c.settleReport(ctx, issue, run, receipt, report.Settlement{State: report.Applied})
}

func (c *HTTPClient) ReturnRunReport(ctx context.Context, issue, run, receipt, reason string) error {
	return c.settleReport(ctx, issue, run, receipt, report.Settlement{State: report.Returned, Reason: reason})
}

func (c *HTTPClient) settleReport(ctx context.Context, issue, run, receipt string, settlement report.Settlement) error {
	return c.request(ctx, http.MethodPost, internalRunPath(issue, run)+"/reports/"+url.PathEscape(receipt)+"/settle", settlement, nil)
}
