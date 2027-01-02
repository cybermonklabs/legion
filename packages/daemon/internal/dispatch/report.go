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
	"strconv"
	"sync"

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

func workflowLaunchPath(issue, run string, launch uint64) string {
	return workflowRunPath(issue, run) + "/launches/" + strconv.FormatUint(launch, 10)
}

const durableReportRoute = "/api/v2/issues/{key}/runs/{run}/reports"
const durableReportLaunchQuery = "?report_write_route=" + report.DurableWriteRoute

type reportRouteCache struct {
	mu        sync.Mutex
	supported *[sha256.Size]byte
}

func (c *HTTPClient) requireDurableReportRoute(ctx context.Context) error {
	const path = "/api/v2/openapi"
	payload, _, err := c.callWithHeaders(ctx, c.httpClient, http.MethodGet, path, "", nil, true, nil)
	if err != nil {
		return fmt.Errorf("could not confirm Dispatch supports durable run reports: %v", err)
	}

	// The current answer must match a document whose durable route we decoded.
	digest := sha256.Sum256(payload)
	cache := &c.reportRoute
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if cache.supported != nil && *cache.supported == digest {
		return nil
	}

	var catalogue struct {
		Paths map[string]struct {
			Put *struct{} `json:"put"`
		} `json:"paths"`
	}
	if err := c.decodeResponse(http.MethodGet, path, payload, &catalogue); err != nil {
		return fmt.Errorf("could not confirm Dispatch supports durable run reports: %v", err)
	}
	if catalogue.Paths[durableReportRoute].Put == nil {
		return errors.New("Dispatch does not advertise durable run reports")
	}
	cache.supported = &digest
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

// SealReportLaunch accounts for a launch number that Dispatch never got, so that it can confirm a later one.
// Dispatch retires a launch that it does hold here, even over an applied report: call RetireReportLaunch first.
func (c *HTTPClient) SealReportLaunch(ctx context.Context, issue, run string, launch uint64) (report.Retirement, error) {
	var sealed report.Retirement
	err := c.request(ctx, http.MethodDelete, workflowLaunchPath(issue, run, launch)+"?downgrade=true", nil, &sealed)
	return sealed, err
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
	return c.putBody(ctx, workflowRunPath(issue, run)+"/reports", key, body)
}

func (c *HTTPClient) putBody(ctx context.Context, path, key string, body []byte) (ReportAnswer, error) {
	bounded, cancel := c.bounded(ctx, http.MethodPut, path)
	defer cancel()
	response, err := c.open(bounded, c.readBack, http.MethodPut, path, key, body, nil)
	if err != nil {
		return ReportAnswer{}, err
	}
	defer response.Body.Close()
	payload, err := io.ReadAll(response.Body)
	if err != nil {
		return ReportAnswer{}, c.unreadAnswer(http.MethodPut, path, err)
	}
	answer := ReportAnswer{Status: response.StatusCode, Body: payload}
	answer.Echoed, answer.Replayed = keyedHeaders(response, key)
	return answer, nil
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
	return c.request(ctx, http.MethodPut, workflowRunPath(issue, run)+"/report-applications/"+url.PathEscape(receipt), nil, nil)
}

func (c *HTTPClient) ReturnRunReport(ctx context.Context, issue, run, receipt, reason string) error {
	body := struct {
		Reason string `json:"reason"`
	}{Reason: reason}
	return c.request(ctx, http.MethodPut, workflowRunPath(issue, run)+"/report-returns/"+url.PathEscape(receipt), body, nil)
}
