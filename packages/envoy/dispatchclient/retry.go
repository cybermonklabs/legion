package dispatchclient

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"mime"
	"net/http"
	"net/http/httptrace"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/contracts"
)

// Retry sends one request and repeats a read or keyed write on a transient refusal or lost
// response. The caller owns the final response body. A request with a body needs GetBody to
// be repeated, and the same Doer must use the same credential on all attempts.
func Retry(ctx context.Context, doer Doer, clock Clock, req *http.Request) (*http.Response, error) {
	response, err, _ := retry(ctx, doer, clock, req, retryOptions{})
	return response, err
}

type retryOptions struct {
	tokenNotChecked bool
	deadlineMargin  time.Duration
}

func retry(ctx context.Context, doer Doer, clock Clock, req *http.Request, options retryOptions) (*http.Response, error, bool) {
	if err := contextError(ctx, clock); err != nil {
		if req.Body != nil {
			req.Body.Close()
		}
		return nil, err, false
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = clock.Now().Add(30 * time.Second)
	}
	lastAsk := deadline.Add(-options.deadlineMargin)
	tooLate := func(at time.Time) bool { return at.After(lastAsk) || !at.Before(deadline) }
	read := isRead(req.Method)
	canReplay := (read || req.Header.Get(contracts.IdempotencyKeyHeader) != "") &&
		(req.Body == nil || req.Body == http.NoBody || req.GetBody != nil)
	request := req.Clone(ctx)
	pauses := [...]time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second}
	attempt := 0
	var priorUncertain bool
	for {
		var sent atomic.Bool
		if !read && canReplay {
			request = request.WithContext(httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{WroteHeaders: func() { sent.Store(true) }}))
		}
		resp, err := doer.Do(request)
		if !canReplay || contextError(ctx, clock) != nil {
			return resp, err, priorUncertain
		}
		tokenRefused := err == nil && !read && tokenNotCheckedResponse(resp)
		tokenRetry := options.tokenNotChecked && tokenRefused
		if !tokenRetry && (attempt == len(pauses) || !retryable(resp, err)) {
			return resp, err, priorUncertain
		}
		now := clock.Now()
		var asked time.Duration
		if resp != nil {
			asked = retryAfter(resp.Header.Get("Retry-After"), now)
		}
		var delay time.Duration
		if tokenRetry {
			delay = asked
			if delay <= 0 {
				delay = time.Second
			}
		} else {
			delay = max(pauses[attempt], asked)
			attempt++
		}
		if tooLate(now.Add(delay)) {
			return resp, err, priorUncertain
		}
		select {
		case <-ctx.Done():
			return resp, err, priorUncertain
		case <-clock.After(delay):
		}
		if contextError(ctx, clock) != nil || tooLate(clock.Now()) {
			return resp, err, priorUncertain
		}

		request = req.Clone(ctx)
		if req.GetBody != nil {
			body, replayErr := req.GetBody()
			if replayErr != nil {
				if resp != nil {
					return resp, err, priorUncertain
				}
				return nil, errors.Join(err, replayErr), priorUncertain
			}
			request.Body = body
		}
		priorUncertain = priorUncertain || (!read && !tokenRefused && mayHaveStored(resp, err, sent.Load()))
		if resp != nil {
			resp.Body.Close()
		}
	}
}

func isRead(method string) bool {
	return method == http.MethodGet || method == http.MethodHead
}

func contextError(ctx context.Context, clock Clock) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if deadline, ok := ctx.Deadline(); ok && !clock.Now().Before(deadline) {
		return context.DeadlineExceeded
	}
	return nil
}

func retryable(resp *http.Response, err error) bool {
	if resp == nil {
		if failure := asAirlockError(err); failure != nil {
			return serverError(failure.Problem.Status)
		}
		return err != nil
	}
	if err != nil {
		return false
	}
	switch resp.StatusCode {
	case http.StatusTooManyRequests, http.StatusRequestTimeout:
		return true
	case http.StatusConflict:
		return responseProblemCode(resp) == contracts.IdempotencyKeyInFlight
	default:
		return serverError(resp.StatusCode)
	}
}

func serverError(status int) bool {
	return status >= 500 && status < 600
}

func mayHaveStored(resp *http.Response, err error, sent bool) bool {
	if resp == nil {
		return sent && asAirlockError(err) == nil
	}
	if own, forwarded := proxyDisposition(resp.Header); own {
		return forwarded
	}
	return serverError(resp.StatusCode) || resp.StatusCode == http.StatusRequestTimeout || resp.StatusCode == http.StatusConflict
}

func tokenNotCheckedResponse(resp *http.Response) bool {
	return resp != nil && isTokenCheckProblem(resp.StatusCode, resp.Header) &&
		tokenNotCheckedCode(resp.StatusCode, responseProblemCode(resp))
}

func isTokenCheckProblem(status int, header http.Header) bool {
	if status != http.StatusTooManyRequests && status != http.StatusServiceUnavailable {
		return false
	}
	if own, _ := proxyDisposition(header); own {
		return false
	}
	mediaType, _, _ := mime.ParseMediaType(header.Get("Content-Type"))
	return mediaType == "application/json" || mediaType == "application/problem+json"
}

func tokenNotCheckedCode(status int, code string) bool {
	switch code {
	case "BROKER_TOKEN_RATE_LIMITED":
		return status == http.StatusTooManyRequests
	case "BROKER_UNAVAILABLE", "PROOF_STORE_UNAVAILABLE":
		return status == http.StatusServiceUnavailable
	default:
		return false
	}
}

func responseProblemCode(resp *http.Response) string {
	const maxProblemBytes = 64 << 10
	body := bufio.NewReaderSize(resp.Body, maxProblemBytes+1)
	resp.Body = struct {
		io.Reader
		io.Closer
	}{body, resp.Body}
	data, err := body.Peek(maxProblemBytes + 1)
	var problem dispatchwire.Problem
	if err != io.EOF || json.Unmarshal(data, &problem) != nil {
		return ""
	}
	return problem.Code
}

func retryAfter(value string, now time.Time) time.Duration {
	value = strings.TrimSpace(value)
	seconds, err := strconv.ParseUint(value, 10, 64)
	if errors.Is(err, strconv.ErrRange) || seconds > uint64(math.MaxInt64/int64(time.Second)) {
		return time.Duration(math.MaxInt64)
	}
	if err == nil {
		return time.Duration(seconds) * time.Second
	}
	if until, err := http.ParseTime(value); err == nil {
		return until.Sub(now)
	}
	return 0
}
