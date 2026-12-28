package secrets

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptrace"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/nettimeout"
	"github.com/sjawhar/envoy/internal/oauthrefusal"
	"github.com/sjawhar/envoy/internal/serverwait"
	"github.com/sjawhar/envoy/tlsalert"
)

const mintResponseLimit = 1 << 20

type mintStatusError struct {
	what, who   string
	code        int
	rateLimited bool
	wait        time.Duration
	waitNamed   bool
}

func (e *mintStatusError) Error() string {
	if e.rateLimited {
		wait := rateLimitedWait
		if e.waitNamed {
			wait = e.wait
		}
		return fmt.Sprintf("%s: %s answered HTTP %d, a rate limit; retry after %ds", e.what, e.who, e.code, int64(math.Ceil(wait.Seconds())))
	}
	return fmt.Sprintf("%s: %s answered HTTP %d", e.what, e.who, e.code)
}

func (e *mintStatusError) Unwrap() error {
	if e.refused() {
		return ErrMintRefused
	}
	return ErrMintUpstream
}

func (e *mintStatusError) refused() bool {
	return oauthrefusal.Refuses(e.code) && !e.rateLimited
}

type mintTransportError struct {
	what, who, class string
	read             bool
	sent             bool
	status           int
}

func (e *mintTransportError) Error() string {
	if e.read {
		return fmt.Sprintf("%s: read %s: %s %s", ErrMintUpstream, e.what, e.who, e.class)
	}
	return fmt.Sprintf("%s: %s: %s %s", ErrMintUpstream, e.what, e.who, e.class)
}

func (e *mintTransportError) Unwrap() error { return ErrMintUpstream }

type mintOversizeError struct {
	what, who string
	limit     int64
	status    int
}

func (e *mintOversizeError) Error() string {
	return fmt.Sprintf("%s: %s: %s answered more than %d bytes", ErrMintUpstream, e.what, e.who, e.limit)
}

func (e *mintOversizeError) Unwrap() error { return ErrMintUpstream }

func answeredStatus(err error) int {
	var transport *mintTransportError
	var oversize *mintOversizeError
	switch {
	case errors.As(err, &transport):
		return transport.status
	case errors.As(err, &oversize):
		return oversize.status
	}
	return 0
}

// rateLimited is whether who's answer, of response and its whole body, is a rate limit, which the
// mint counts rate_limited and may retry after its wait. GitHub's 401, 403 and 429, the statuses
// GitHub refuses a call with and the refusal rule reads, are read by that rule
// (githubrate.ReadBody), the one githubrate.LogRefusal writes the same answer's line by, so such an
// attempt counts rate_limited where that line is github_quota_refusal: a refusal of class primary
// or secondary, and an unclassified one only for a 429, which is always a refusal. A refusal of no
// rate (a 401, a 403 of a non-rate message) is none, whatever its X-RateLimit-Remaining or
// Retry-After say, and so is a 403 whose headers and body name no limit. Any other status of
// GitHub's, a 422 among them, is outside that rule, which reads no such answer as a refusal since
// GitHub documents its rate refusals as 403 and 429 alone, and keeps the reading below: a 422 with
// X-RateLimit-Remaining 0 or a Retry-After is still a rate limit, the upstream's trouble, not the
// scope's refusal that githubapp's refusal reads a 422 as, and writes no refusal line. The
// Kubernetes API's answer is one for a 429 alone, since its diagnostic body can echo a
// ServiceAccount name. Any other answer is one for a 429, X-RateLimit-Remaining 0 or a body that
// names a rate limit, and GitHub's below 500 for a Retry-After too.
func rateLimited(who string, response *http.Response, body []byte) bool {
	if who == "Kubernetes" {
		return response.StatusCode == http.StatusTooManyRequests
	}
	if who == "GitHub" {
		switch response.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests:
			switch reading := githubrate.ReadBody(response.StatusCode, response.Header, body, true); {
			case reading.NonRate != "":
				return false
			case reading.Class == githubrate.PrimaryLimit.RefusalClass(), reading.Class == githubrate.SecondaryLimit.RefusalClass():
				return true
			case reading.Class == githubrate.UnclassifiedLimit.RefusalClass():
				return response.StatusCode == http.StatusTooManyRequests
			}
			return false
		}
	}
	if response.StatusCode == http.StatusTooManyRequests || response.Header.Get("X-RateLimit-Remaining") == "0" {
		return true
	}
	if who == "GitHub" && response.StatusCode < http.StatusInternalServerError && response.Header.Get("Retry-After") != "" {
		return true
	}
	lower := bytes.ToLower(body)
	return bytes.Contains(lower, []byte("rate limit")) || bytes.Contains(lower, []byte("ratelimit")) || bytes.Contains(lower, []byte("rate_limit"))
}

func serverWait(header http.Header, rateLimited bool, now time.Time) (time.Duration, bool) {
	if wait, named := serverwait.Read(header, now); named {
		return wait, true
	}
	if rateLimited {
		return rateLimitedWait, true
	}
	return 0, false
}

func mintCall(mint *mintRetry, client *http.Client, request *http.Request, what, who string, want int, limit int64, resendLost bool, answered func([]byte, error)) ([]byte, error) {
	return watchedMintCall(mint, client, request, what, who, want, limit, resendLost, answered, nil)
}

// watchedMintCall is mintCall that also hands refused each attempt's answer that is not the one it
// wants, with its status, its headers, the bytes of its body it read, and whether those are the
// whole body: one cut off or past limit is handed too.
func watchedMintCall(mint *mintRetry, client *http.Client, request *http.Request, what, who string, want int, limit int64, resendLost bool,
	answered func([]byte, error), refused func(status int, header http.Header, body []byte, whole bool)) ([]byte, error) {
	if client == nil {
		client = ownClient
	}
	ctx := request.Context()
	resendable := request.Body == nil || request.Body == http.NoBody || request.GetBody != nil
	for attempt := 1; ; attempt++ {
		body, header, err := mintAttempt(client, request, attempt, mint.retry, what, who, want, limit, nil)
		if refused != nil {
			if status := (*mintStatusError)(nil); errors.As(err, &status) {
				refused(status.code, header, body, true)
			} else if code := answeredStatus(err); code != 0 {
				refused(code, header, body, false)
			}
		}
		outcome, retry := classify(ctx, err)
		mint.count(outcome, attempt)
		if err == nil {
			return body, nil
		}
		if answered != nil && answeredStatus(err) == want {
			answered(body, err)
		}
		var transport *mintTransportError
		served := errors.As(err, &transport) && transport.sent
		if !retry || !resendable || served && !resendLost || !mint.again(ctx, attempt, err) {
			return body, &attemptsError{err: err, attempts: attempt}
		}
	}
}

type WaitArm func(ctx context.Context, bound time.Duration) (context.Context, context.CancelFunc)

func (arm WaitArm) within(ctx context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
	if arm == nil {
		return context.WithTimeout(ctx, bound)
	}
	return arm(ctx, bound)
}

func mintAttempt(client *http.Client, request *http.Request, attempt int, retry *Retry, what, who string, want int, limit int64, arm WaitArm) ([]byte, http.Header, error) {
	var ctx context.Context
	var cancel context.CancelFunc
	if arm != nil {
		ctx, cancel = arm(request.Context(), mintAttemptTimeout)
	} else {
		ctx, cancel = retry.attemptContext(request.Context())
	}
	defer cancel()
	var askedConnection, gotConnection atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GetConn: func(string) { askedConnection.Store(true) },
		GotConn: func(httptrace.GotConnInfo) { gotConnection.Store(true) },
	})
	sent := request.Clone(ctx)
	if attempt > 1 && request.GetBody != nil {
		body, err := request.GetBody()
		if err != nil {
			return nil, nil, fmt.Errorf("%w: %s: its request could not be sent again", ErrMintUpstream, what)
		}
		sent.Body = body
	}
	response, err := client.Do(sent)
	if err != nil {
		noConnection := tracesConnections(client) && askedConnection.Load() && !gotConnection.Load()
		return nil, nil, &mintTransportError{what: what, who: who, class: TransportFailure(request.Context(), err), sent: !noConnection && !beforeConnection(err)}
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil {
		return body, response.Header, &mintTransportError{what: what, who: who, class: TransportFailure(request.Context(), err), read: true, sent: true, status: response.StatusCode}
	}
	if int64(len(body)) > limit {
		return body[:limit], response.Header, &mintOversizeError{what: what, who: who, limit: limit, status: response.StatusCode}
	}
	if response.StatusCode != want {
		limited := rateLimited(who, response, body)
		wait, named := serverWait(response.Header, limited, retry.now())
		return body, response.Header, &mintStatusError{what: what, who: who, code: response.StatusCode, rateLimited: limited, wait: wait, waitNamed: named}
	}
	return body, response.Header, nil
}

var ownTransport = newOwnTransport()

var ownClient = &http.Client{Transport: ownTransport}

func newOwnTransport() *http.Transport {
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	return &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
}

var tracedTransports sync.Map

func init() { tracedTransports.Store(ownTransport, struct{}{}) }

func tracesConnections(client *http.Client) bool {
	transport, isStandard := client.Transport.(*http.Transport)
	if !isStandard {
		return false
	}
	_, traced := tracedTransports.Load(transport)
	return traced
}

func classify(ctx context.Context, err error) (outcome string, retry bool) {
	var status *mintStatusError
	var transport *mintTransportError
	switch {
	case err == nil:
		return attemptOK, false
	case errors.As(err, &status):
		switch {
		case status.rateLimited:
			return attemptRateLimited, true
		case oauthrefusal.Outage(status.code):
			return attemptUpstream, true
		case status.refused():
			return attemptRefused, false
		}
		return attemptUpstream, false
	case errors.As(err, &transport):
		switch {
		case errors.Is(ctx.Err(), context.Canceled):
			return attemptCancelled, false
		case ctx.Err() != nil:
			return attemptUpstream, false
		}
		return attemptUpstream, true
	}
	return attemptUpstream, false
}

func beforeConnection(err error) bool {
	var dns *net.DNSError
	var op *net.OpError
	var certificate *tls.CertificateVerificationError
	switch {
	case errors.As(err, &dns), errors.As(err, &certificate):
		return true
	case errors.As(err, &op):
		return op.Op == "dial"
	}
	return false
}

func TransportFailure(ctx context.Context, err error) string {
	var dns *net.DNSError
	var op *net.OpError
	var certificate *tls.CertificateVerificationError
	var record tls.RecordHeaderError
	switch {
	case errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled):
		return "was cancelled before it answered"
	case nettimeout.InChain(err):
		return "did not answer in time"
	case errors.As(err, &dns):
		return "could not be resolved"
	case errors.As(err, &certificate) || errors.As(err, &record):
		return "failed its TLS handshake"
	case tlsalert.In(err):
		return "answered, but the TLS exchange failed"
	case errors.As(err, &op):
		return "could not be reached"
	case errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF):
		return "ended its answer early"
	}
	return "gave no usable HTTP answer"
}
