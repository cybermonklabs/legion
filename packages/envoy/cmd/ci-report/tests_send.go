package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/httpoutage"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	airlockplaceholder "github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/runnerlog"
)

const testReportDeliveryBound = 2 * time.Minute

type reportBinding struct {
	Issue           string `json:"issue"`
	Block           string `json:"block"`
	TestID          string `json:"test_id"`
	Revision        int    `json:"revision"`
	CurrentRevision int    `json:"current_revision"`
}

type testReportReceipt struct {
	ReportID int64           `json:"report_id"`
	Refused  []reportBinding `json:"refused"`
	Stale    []reportBinding `json:"stale"`
}

func sendTestReport(ctx context.Context, client *http.Client, output, project string, stderr io.Writer) (resultErr error) {
	deadline := time.Now().Add(testReportDeliveryBound)
	if value := os.Getenv("CI_REPORT_DEADLINE"); value != "" {
		earlier, err := time.Parse(time.RFC3339Nano, value)
		if err != nil {
			return errors.New("CI_REPORT_DEADLINE must be an RFC3339 timestamp")
		}
		if earlier.Before(deadline) {
			deadline = earlier
		}
	}
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	deadline, _ = ctx.Deadline()

	path := filepath.Join(output, "report.json")
	body, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var identity testReportMeta
	if err := json.Unmarshal(body, &identity); err != nil || identity.RunID <= 0 || identity.RunAttempt <= 0 {
		return errors.New("report.json does not contain a prepared test report")
	}

	var summary io.Writer = io.Discard
	if path := os.Getenv("GITHUB_STEP_SUMMARY"); path != "" {
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0600)
		if err != nil {
			return fmt.Errorf("open GitHub step summary: %w", err)
		}
		defer func() { resultErr = errors.Join(resultErr, file.Close()) }()
		summary = file
	}
	token := os.Getenv(resultsToken)
	var summaryErr error
	line := func(format string, args ...any) {
		value := withoutToken(fmt.Sprintf(format, args...), token)
		say(stderr, "%s", value)
		if summaryErr == nil {
			_, summaryErr = fmt.Fprintln(summary, "- "+html.EscapeString(runnerlog.Printable(value)))
		}
	}
	if _, err := fmt.Fprintf(summary, "\n### Dispatch test report: run %d, attempt %d\n\n", identity.RunID, identity.RunAttempt); err != nil {
		return fmt.Errorf("write GitHub step summary: %w", err)
	}
	defer func() {
		if resultErr != nil {
			line("Report not confirmed by Dispatch; report.json was kept for this attempt: %s", resultErr)
		}
		if summaryErr != nil {
			resultErr = errors.Join(resultErr, fmt.Errorf("write GitHub step summary: %w", summaryErr))
		}
	}()
	if !airlockplaceholder.Whole(token, airlockplaceholder.MintedPrefix(oauthwire.AirlockResultsWord)) {
		return errors.New("send requires a results credential from agent-secrets result-grant")
	}
	base, err := url.Parse(os.Getenv("DISPATCH_URL"))
	if err != nil || base.Scheme != "https" || base.Hostname() == "" || base.User != nil ||
		base.Path != "" && base.Path != "/" || base.RawQuery != "" || base.ForceQuery || base.Fragment != "" {
		return errors.New("DISPATCH_URL must be an HTTPS origin")
	}
	base.Path = "/api/v2/projects/" + project + "/test-reports"
	endpoint := base.String()
	if client == nil {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.OnProxyConnectResponse = func(_ context.Context, _ *url.URL, _ *http.Request, res *http.Response) error {
			if res.StatusCode == http.StatusOK {
				return nil
			}
			return reportHTTPFailure(res, true, "")
		}
		defer transport.CloseIdleConnections()
		client = &http.Client{Transport: transport}
	}
	noRedirect := *client
	noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	// The route deduplicates identical reports for a run attempt. Every retry uses the exact
	// prepared bytes, including after a connection broke before we could read the receipt.
	for attempt, delay := 1, time.Second; ; attempt, delay = attempt+1, delay*2 {
		if err := ctx.Err(); err != nil {
			return err
		}
		receipt, failure := postPreparedReport(ctx, &noRedirect, endpoint, token, body)
		if failure == nil {
			line("Stored run %d attempt %d; report_id: %d", identity.RunID, identity.RunAttempt, receipt.ReportID)
			for _, binding := range receipt.Refused {
				line("Refused %s#%s for %s", binding.Issue, binding.Block, binding.TestID)
			}
			for _, binding := range receipt.Stale {
				line("Stale %s#%s for %s: revision %d, current revision %d", binding.Issue, binding.Block, binding.TestID, binding.Revision, binding.CurrentRevision)
			}
			return nil
		}
		line("Delivery attempt %d failed: %s", attempt, failure)
		if !failure.retry {
			return failure
		}
		wait := max(delay, failure.wait)
		if wait >= time.Until(deadline) {
			<-ctx.Done()
			return fmt.Errorf("delivery ended before the next retry (%w): %w", ctx.Err(), failure)
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("delivery ended before the next retry (%w): %w", ctx.Err(), failure)
		case <-timer.C:
		}
	}
}

type testReportFailure struct {
	message string
	retry   bool
	wait    time.Duration
}

func (e *testReportFailure) Error() string { return e.message }

var testReportResponseCode = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)

func reportHTTPFailure(res *http.Response, tunnel bool, dispatchCode string) *testReportFailure {
	service := "Dispatch"
	code := res.Header.Get("Cipher-Proxy-Code")
	if tunnel || code != "" {
		service = "airlock proxy"
	} else {
		code = dispatchCode
	}
	message := fmt.Sprintf("%s answered HTTP %d", service, res.StatusCode)
	if testReportResponseCode.MatchString(code) {
		message += " " + code
	}
	retry := code != grantNotLive && httpoutage.Is(res.StatusCode) &&
		res.StatusCode != http.StatusNotImplemented && res.StatusCode != http.StatusHTTPVersionNotSupported
	return &testReportFailure{
		message: message,
		retry:   retry,
		wait:    testReportRetryAfter(res.Header.Get("Retry-After")),
	}
}

func testReportRetryAfter(value string) time.Duration {
	if seconds, err := strconv.ParseUint(value, 10, 64); err == nil {
		return time.Duration(min(seconds, uint64(testReportDeliveryBound/time.Second))) * time.Second
	}
	if at, err := http.ParseTime(value); err == nil {
		return time.Until(at)
	}
	return 0
}

func postPreparedReport(ctx context.Context, client *http.Client, endpoint, token string, body []byte) (testReportReceipt, *testReportFailure) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return testReportReceipt{}, &testReportFailure{message: "could not make the Dispatch request"}
	}
	request.Header.Set("Authorization", "DPoP "+token)
	request.Header.Set("Content-Type", "application/json")
	res, err := client.Do(request)
	if err != nil {
		var proxy *testReportFailure
		if errors.As(err, &proxy) {
			return testReportReceipt{}, proxy
		}
		if ctx.Err() != nil {
			return testReportReceipt{}, &testReportFailure{message: "request ended: " + ctx.Err().Error()}
		}
		// Transport errors can include the proxy URL with its credential; never print them.
		return testReportReceipt{}, &testReportFailure{message: "request to Dispatch failed without an HTTP answer", retry: temporaryReportNetworkError(err)}
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusCreated {
		var response struct {
			Code string `json:"code"`
		}
		_ = json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&response)
		return testReportReceipt{}, reportHTTPFailure(res, false, response.Code)
	}
	var receipt testReportReceipt
	dec := json.NewDecoder(res.Body)
	if err := dec.Decode(&receipt); err != nil {
		return testReportReceipt{}, &testReportFailure{message: "Dispatch answered HTTP 201 without a readable report receipt", retry: temporaryReportNetworkError(err)}
	}
	if err := dec.Decode(new(json.RawMessage)); receipt.ReportID <= 0 || err != io.EOF {
		return testReportReceipt{}, &testReportFailure{message: "Dispatch answered HTTP 201 without a valid report receipt", retry: temporaryReportNetworkError(err) && err != io.EOF}
	}
	return receipt, nil
}

func temporaryReportNetworkError(err error) bool {
	var timeout net.Error
	var dns *net.DNSError
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.EPIPE) ||
		(errors.As(err, &timeout) && timeout.Timeout()) || (errors.As(err, &dns) && dns.IsTemporary)
}
