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
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/contracts"
)

// Retry sends one request and repeats a read or keyed write on a transient refusal or lost
// response. The caller owns the final response body. A request with a body needs GetBody to
// be repeated, and the same Doer must use the same credential on all attempts.
func Retry(ctx context.Context, doer Doer, clock Clock, req *http.Request) (*http.Response, error) {
	return retry(ctx, doer, clock, req, retryOptions{})
}

type retryOptions struct {
	tokenNotChecked bool
}

func retry(ctx context.Context, doer Doer, clock Clock, req *http.Request, options retryOptions) (*http.Response, error) {
	if err := contextError(ctx, clock); err != nil {
		if req.Body != nil {
			req.Body.Close()
		}
		return nil, err
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = clock.Now().Add(30 * time.Second)
	}
	canReplay := (isRead(req.Method) || req.Header.Get(contracts.IdempotencyKeyHeader) != "") &&
		(req.Body == nil || req.Body == http.NoBody || req.GetBody != nil)
	request := req.Clone(ctx)
	pauses := [...]time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second}
	attempt := 0
	for {
		resp, err := doer.Do(request)
		if !canReplay || contextError(ctx, clock) != nil {
			return resp, err
		}
		tokenRetry := options.tokenNotChecked && err == nil && !isRead(req.Method) && tokenNotCheckedResponse(resp)
		if !tokenRetry && (attempt == len(pauses) || !retryable(resp, err)) {
			return resp, err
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
		if !now.Add(delay).Before(deadline) {
			return resp, err
		}
		select {
		case <-ctx.Done():
			return resp, err
		case <-clock.After(delay):
		}
		if contextError(ctx, clock) != nil || !clock.Now().Before(deadline) {
			return resp, err
		}

		request = req.Clone(ctx)
		if req.GetBody != nil {
			body, replayErr := req.GetBody()
			if replayErr != nil {
				if resp != nil {
					return resp, err
				}
				return nil, errors.Join(err, replayErr)
			}
			request.Body = body
		}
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
		return resp.StatusCode >= 500 && resp.StatusCode < 600
	}
}

const (
	proxyCodeHeader      = "Cipher-Proxy-Code"
	proxyForwardedHeader = "Cipher-Proxy-Forwarded"
)

func tokenNotCheckedResponse(resp *http.Response) bool {
	return resp != nil && isTokenCheckProblem(resp.StatusCode, resp.Header) &&
		tokenNotCheckedCode(resp.StatusCode, responseProblemCode(resp))
}

func isTokenCheckProblem(status int, header http.Header) bool {
	if status != http.StatusTooManyRequests && status != http.StatusServiceUnavailable {
		return false
	}
	forwarded := strings.ToLower(strings.TrimSpace(header.Get(proxyForwardedHeader)))
	if forwarded == "unknown" || forwarded == "false" || (forwarded != "true" && header.Get(proxyCodeHeader) != "") {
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
