package dispatchlauncher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/launcherwire"
)

// SendState classifies one exchange of a saved request.
type SendState string

const (
	// SendPending means that the launcher may send the request again.
	SendPending SendState = "pending"
	// SendFinal means that Dispatch confirmed the request.
	SendFinal SendState = "final"
	// SendRefused means that Dispatch gave a permanent refusal under the request key.
	SendRefused SendState = "refused"
)

// SendResult gives the key, verdict and reason of one exchange. Answer holds the exact HTTP reply
// when one was read. NotYet distinguishes a Dispatch answer that can change from a lost answer.
// Sent gives the root report acknowledgement, including when Dispatch echoes the key and the body is incomplete.
type SendResult struct {
	Key    string
	State  SendState
	Code   string
	Detail string
	Answer launcherwire.SavedAnswer
	NotYet bool
	Sent   bool
}

// SendSaved sends one saved report or wait with the caller's credential from doer.
// Pass launcherRetry when the launcher resends the request so a historical receipt settles it.
// The caller keeps final answers and decides whether to resend a pending request.
func SendSaved(ctx context.Context, doer Doer, clock Clock, dispatchURL string, request launcherwire.SavedRequest, launcherRetry bool) (SendResult, error) {
	var key, method, path, body, expected string
	var isReport bool
	switch saved := request.(type) {
	case launcherwire.SavedReport:
		key, method, path, body = saved.Key, saved.Method, saved.Path, saved.Body
		expected = saveReportRoute(saved.Issue, saved.Attempt)
		isReport = true
	case launcherwire.SavedWait:
		key, method, path, body = saved.Key, saved.Method, saved.Path, saved.Body
		expected = saveWaitRoute(saved.Issue, saved.Key)
	default:
		return SendResult{}, saveFailure("INVALID_SAVED_REQUEST", "invalid saved request type")
	}
	result := SendResult{Key: key}
	if key == "" || method != http.MethodPut || path != expected {
		return result, saveFailure("INVALID_SAVED_REQUEST", "saved request has an invalid key, method or path")
	}
	base, err := url.Parse(dispatchURL)
	if err != nil || base.Host == "" || (base.Scheme != "http" && base.Scheme != "https") || base.User != nil || base.RawQuery != "" || base.ForceQuery || base.Fragment != "" {
		return result, saveFailure("INVALID_DISPATCH_URL", "Dispatch URL must be an HTTP or HTTPS address without credentials, a query or a fragment")
	}
	ctx, cancel := saveDeadline(ctx, clock, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(dispatchURL, "/")+path, strings.NewReader(body))
	if err != nil {
		return result, saveFailure("INVALID_SAVED_REQUEST", "could not construct the saved Dispatch request")
	}
	req.GetBody = nil
	req.Header.Set(contracts.IdempotencyKeyHeader, key)
	req.Header.Set("Content-Type", "application/json")
	response, err := doer.Do(req)
	if err != nil {
		if errors.Is(context.Cause(ctx), context.DeadlineExceeded) {
			return result.pending("DISPATCH_TIMEOUT", "Dispatch response headers timed out", false), nil
		}
		return result.pending("DISPATCH_NO_ANSWER", "no answer from Dispatch", false), nil
	}
	echo := response.Header.Values(contracts.IdempotencyKeyHeader)
	echoesKey := len(echo) == 1 && echo[0] == key
	result.Sent = echoesKey
	var closeBody sync.Once
	closeResponse := func() { closeBody.Do(func() { _ = response.Body.Close() }) }
	stopClosing := context.AfterFunc(ctx, closeResponse)
	defer closeResponse()
	defer stopClosing()
	data, err := io.ReadAll(response.Body)
	if errors.Is(context.Cause(ctx), context.DeadlineExceeded) {
		return result.pending("DISPATCH_TIMEOUT", "Dispatch response body timed out", false), nil
	}
	if err != nil || ctx.Err() != nil {
		return result.pending("DISPATCH_NO_ANSWER", "Dispatch response was interrupted", false), nil
	}
	result.Answer = launcherwire.SavedAnswer{Status: response.StatusCode, Body: string(data), At: clock.Now().UTC()}
	result = saveClassify(result, echoesKey, isReport, launcherRetry)
	result.Sent = result.State != SendPending || result.NotYet
	return result, nil
}

func (r SendResult) pending(code, detail string, notYet bool) SendResult {
	r.State, r.Code, r.Detail, r.NotYet = SendPending, code, detail, notYet
	return r
}

func saveClassify(result SendResult, echoesKey, isReport, launcherRetry bool) SendResult {
	status := result.Answer.Status
	var problem dispatchwire.Problem
	_ = json.Unmarshal([]byte(result.Answer.Body), &problem)
	code := strings.TrimSpace(problem.Code)
	httpDetail := fmt.Sprintf("Dispatch answered HTTP %d", status)
	switch {
	case status == http.StatusUnauthorized:
		return result.pending("DISPATCH_LOGIN_FAILED", httpDetail+" and refused the worker login", false)
	case status == http.StatusRequestTimeout, status == http.StatusTooManyRequests:
		return result.pending("DISPATCH_NO_ANSWER", httpDetail, false)
	case status == http.StatusConflict && code == contracts.IdempotencyKeyInFlight:
		return result.pending(contracts.IdempotencyKeyInFlight, "the request key is still in flight", false)
	case (status == 502 || status == 503 || status == 504) && code == "":
		return result.pending("DISPATCH_NO_ANSWER", httpDetail+" without a Dispatch code", false)
	case !echoesKey:
		return result.pending("DISPATCH_KEY_UNCONFIRMED", httpDetail+" and did not echo the saved request key", code != "")
	case status == http.StatusConflict && code == contracts.IdempotencyKeyCommitted:
		return result.pending(contracts.IdempotencyKeyCommitted, "the key was committed and the answer is unavailable", true)
	case status/100 == 2 && code == contracts.IdempotencyAnswerNotKept:
		return result.pending(contracts.IdempotencyAnswerNotKept, "the answer was not kept", true)
	case isReport && status == http.StatusServiceUnavailable && code == "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE":
		return result.pending(code, httpDetail+" and could not confirm the pull request identity yet", true)
	case status == http.StatusForbidden && code != "", status/100 == 5 && !(status == http.StatusServiceUnavailable && code == contracts.CheckStatesUnsettled):
		return result.pending("DISPATCH_TEMPORARY", httpDetail, code != "")
	case status/100 == 2:
		if isReport && !launcherRetry && status == http.StatusOK {
			var receipt report.Receipt
			if json.Unmarshal([]byte(result.Answer.Body), &receipt) == nil && receipt.Status == report.Historical {
				return result.pending("HISTORICAL_REPORT", "Dispatch kept the report as history because the launch is over", true)
			}
		}
		result.State = SendFinal
	case status/100 == 4 || status == http.StatusServiceUnavailable && code == contracts.CheckStatesUnsettled:
		result.State, result.Code = SendRefused, code
		if result.Code == "" {
			result.Code = "DISPATCH_REFUSED"
		}
		if reason := strings.TrimSpace(problem.Error); reason != "" {
			result.Detail = reason
		} else if reason := strings.TrimSpace(problem.Detail); reason != "" {
			result.Detail = reason
		} else {
			result.Detail = httpDetail
		}
	default:
		return result.pending("DISPATCH_NO_ANSWER", httpDetail, false)
	}
	return result
}
