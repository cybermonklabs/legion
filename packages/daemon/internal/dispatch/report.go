package dispatch

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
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

func workflowRunPath(issue, run string) string {
	return "/api/v2/issues/" + url.PathEscape(issue) + "/runs/" + url.PathEscape(run)
}

func workflowLaunchPath(issue, run string, launch uint64) string {
	return workflowRunPath(issue, run) + "/launches/" + strconv.FormatUint(launch, 10)
}

const durableReportRoute = "/api/v2/issues/{key}/runs/{run}/reports"
const durableReportLaunchQuery = "?report_write_route=" + report.DurableWriteRoute

func (c *HTTPClient) requireDurableReportRoute(ctx context.Context) error {
	var catalogue struct {
		Paths map[string]struct {
			Put *struct{} `json:"put"`
		} `json:"paths"`
	}
	if err := c.request(ctx, http.MethodGet, "/api/v2/openapi", nil, &catalogue); err != nil {
		return fmt.Errorf("could not confirm Dispatch supports durable run reports: %v", err)
	}
	if catalogue.Paths[durableReportRoute].Put == nil {
		return errors.New("Dispatch does not advertise durable run reports")
	}
	return nil
}

func (c *HTTPClient) BindReportLaunch(ctx context.Context, issue, run string, launch uint64, write report.Binding) error {
	if err := c.requireDurableReportRoute(ctx); err != nil {
		return err
	}
	path := workflowLaunchPath(issue, run, launch) + durableReportLaunchQuery
	err := c.request(ctx, http.MethodPut, path, write, nil)
	if NoRoute(err) || NoRouteAtV2(err) {
		return fmt.Errorf("Dispatch could not confirm the durable report binding: %v", err)
	}
	return err
}

func (c *HTTPClient) RetireReportLaunch(ctx context.Context, issue, run string, launch uint64) (report.Retirement, error) {
	var retired report.Retirement
	err := c.request(ctx, http.MethodDelete, workflowLaunchPath(issue, run, launch), nil, &retired)
	return retired, err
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
	key, err := ForwardReportKey(issue, run, write)
	if err != nil {
		return receipt, err
	}
	err = c.requestKeyed(ctx, http.MethodPut, workflowRunPath(issue, run)+"/reports", key, write, &receipt)
	return receipt, err
}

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
	return c.request(ctx, http.MethodPut, workflowRunPath(issue, run)+"/report-applications/"+url.PathEscape(receipt), struct{}{}, nil)
}

// ReturnTaskRunReport returns a receipt using the original task's binding proof.
func (c *HTTPClient) ReturnTaskRunReport(ctx context.Context, launch claim.TaskLaunch, session string, proof claim.TaskLaunchProof, receipt, reason string) error {
	if session == "" || proof.TeamRun == "" || proof.BindingID == "" {
		return errors.New("returning a task report requires its exact launch proof")
	}
	headers := http.Header{}
	headers.Set("X-Dispatch-Task-Session", session)
	headers.Set("X-Dispatch-Task-Team", proof.TeamRun)
	headers.Set("X-Dispatch-Task-Binding", proof.BindingID)
	body := struct {
		Reason string `json:"reason"`
	}{Reason: reason}
	path := workflowRunPath(launch.Issue, launch.Attempt) + "/report-returns/" + url.PathEscape(receipt)
	_, err := c.callWithHeaders(ctx, c.httpClient, http.MethodPut, path, "", body, true, headers)
	return err
}

func (c *HTTPClient) ReturnRunReport(ctx context.Context, issue, run, receipt, reason string) error {
	body := struct {
		Reason string `json:"reason"`
	}{Reason: reason}
	return c.request(ctx, http.MethodPut, workflowRunPath(issue, run)+"/report-returns/"+url.PathEscape(receipt), body, nil)
}
