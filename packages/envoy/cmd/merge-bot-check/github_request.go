package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

var errGitHubRedirectOrigin = errors.New("refusing GitHub's redirect to another origin")

const (
	rateLimitResends  = 3
	rateLimitDeadline = 30 * time.Minute
)

type rateLimits struct {
	mu    sync.Mutex
	since time.Time
	stop  context.CancelCauseFunc
}

func (l *rateLimits) refused(now time.Time) time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.since.IsZero() {
		l.since = now
	}
	return l.since
}

func (l *rateLimits) answered() {
	l.mu.Lock()
	l.since = time.Time{}
	l.mu.Unlock()
}

func (l *rateLimits) open() time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.since
}

func (l *rateLimits) end(refusal *rateLimitError) error {
	if l.stop != nil {
		l.stop(refusal)
	}
	return refusal
}

type rateLimitError struct {
	method, path string
	status, sent int
	since, next  time.Time
}

func (e *rateLimitError) Error() string {
	refusal := fmt.Sprintf("GitHub %s %s: HTTP %d, refused for a rate limit", e.method, e.path, e.status)
	if e.next.IsZero() {
		return fmt.Sprintf("%s %d times; merge-bot-check sends a read that GitHub refuses for a rate limit again at most %d times, so run it again once the limit lifts", refusal, e.sent, rateLimitResends)
	}
	return fmt.Sprintf("%s; GitHub has refused merge-bot-check's reads since %s with none answered between, and a try at %s would pass merge-bot-check's %.0f-minute deadline after that first refusal, so run it again once the limit lifts",
		refusal, e.since.UTC().Format(time.RFC3339), e.next.UTC().Format(time.RFC3339), rateLimitDeadline.Minutes())
}

func (c *apiClient) request(ctx context.Context, method, path string, body any) ([]byte, http.Header, error) {
	b, headers, _, err := c.requestWithStatus(ctx, method, path, body)
	return b, headers, err
}

func (c *apiClient) requestWithStatus(ctx context.Context, method, path string, body any) ([]byte, http.Header, int, error) {
	client := *c.http
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		first := via[0].URL
		if req.URL.Scheme != first.Scheme || req.URL.Host != first.Host {
			return errGitHubRedirectOrigin
		}
		if c.http.CheckRedirect != nil {
			return c.http.CheckRedirect(req, via)
		}
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		return nil
	}
	resp, sent, err := c.respond(ctx, &client, method, path, body)
	if err != nil {
		return nil, nil, 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, inputLimit+1))
	if err != nil || len(b) > inputLimit {
		return nil, nil, resp.StatusCode, fmt.Errorf("GitHub %s: response unreadable or exceeds %d bytes", sent, inputLimit)
	}
	return b, resp.Header, resp.StatusCode, nil
}

func (c *apiClient) respond(ctx context.Context, client *http.Client, method, path string, body any) (*http.Response, string, error) {
	canRenew := true
	var secondary time.Duration
	limits := cmp.Or(c.rateLimits, &rateLimits{})
	resends := 0
	var refusal *rateLimitError
	for {
		if err := c.verdictBudget.wait(ctx); err != nil {
			return nil, "", fmt.Errorf("GitHub %s %s: rate-limit wait: %w", method, path, err)
		}
		held, err := c.budget.pace(ctx, strings.TrimPrefix(path, c.github))
		if err != nil {
			return nil, "", err
		}
		if c.tokenCommand != "" && (held || !cmp.Or(c.clock, clock.Real()).Now().Before(c.tokenRenewAt)) {
			if err := c.renewToken(ctx); err != nil {
				return nil, "", err
			}
		}
		req, err := c.newRequest(ctx, method, path, body)
		if err != nil {
			return nil, "", err
		}
		if refusal != nil {
			if err := c.withinDeadline(limits, refusal); err != nil {
				return nil, "", err
			}
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, "", requestFailed(method, req.URL.Path, err)
		}
		c.budget.note(resp.Header)
		if c.budget.refused(resp) {
			_ = resp.Body.Close()
			refusal = &rateLimitError{method: method, path: req.URL.RequestURI(), status: resp.StatusCode}
			if err := c.resend(limits, &resends, path, refusal); err != nil {
				return nil, "", err
			}
			continue
		}
		if resp.StatusCode == http.StatusUnauthorized && c.tokenCommand != "" {
			_ = resp.Body.Close()
			if !canRenew {
				return nil, "", fmt.Errorf("GitHub %s %s: HTTP 401 again with the new token --github-token-command gave (exit 0)", method, req.URL.Path)
			}
			if err := c.renewToken(ctx); err != nil {
				return nil, "", err
			}
			canRenew = false
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			var answer struct {
				Message string `json:"message"`
			}
			const errorBodyLimit = 1 << 16
			raw, readErr := io.ReadAll(io.LimitReader(resp.Body, errorBodyLimit+1))
			if readErr != nil || len(raw) > errorBodyLimit {
				raw = nil
			}
			_ = json.Unmarshal(raw, &answer)
			_ = resp.Body.Close()
			if c.verdictBudget.retry(resp.StatusCode, resp.Header, answer.Message, &secondary) {
				refusal = &rateLimitError{method: method, path: req.URL.RequestURI(), status: resp.StatusCode}
				if err := c.resend(limits, &resends, path, refusal); err != nil {
					return nil, "", err
				}
				continue
			}
			if resp.StatusCode != http.StatusUnauthorized {
				limits.answered()
			}
			return nil, "", &statusError{method: method, path: req.URL.Path, status: resp.StatusCode, message: answer.Message, body: raw}
		}
		limits.answered()
		c.verdictBudget.observe(resp.Header)
		return resp, req.URL.Path, nil
	}
}

func (c *apiClient) resend(limits *rateLimits, resends *int, path string, refusal *rateLimitError) error {
	now := cmp.Or(c.clock, clock.Real()).Now()
	refusal.since = limits.refused(now)
	next := c.verdictBudget.heldUntil()
	if reset, held := c.budget.hold(strings.TrimPrefix(path, c.github)); held {
		if at := goalSendAt(reset, now); at.After(next) {
			next = at
		}
	}
	switch {
	case *resends == rateLimitResends:
		refusal.sent = rateLimitResends + 1
	case next.After(refusal.since.Add(rateLimitDeadline)):
		refusal.next = next
	default:
		*resends++
		return nil
	}
	return limits.end(refusal)
}

func (c *apiClient) withinDeadline(limits *rateLimits, refusal *rateLimitError) error {
	now := cmp.Or(c.clock, clock.Real()).Now()
	since := limits.open()
	if since.IsZero() || !now.After(since.Add(rateLimitDeadline)) {
		return nil
	}
	refusal.since, refusal.next = since, now
	return limits.end(refusal)
}

const goalBudgetFloor = 5000

const goalSearchPath = "/search/issues"

type goalBudget struct {
	remaining, limit int
	coreReset        time.Time
	searchReset      time.Time
	clock            clock.Clock
}

func (b *goalBudget) note(headers http.Header) {
	if b == nil {
		return
	}
	switch headers.Get("X-RateLimit-Resource") {
	case "", "core":
		remaining, err := strconv.Atoi(headers.Get("X-RateLimit-Remaining"))
		if err != nil {
			return
		}
		b.remaining, b.coreReset = remaining, goalReset(headers, time.Hour, cmp.Or(b.clock, clock.Real()))
		if limit, err := strconv.Atoi(headers.Get("X-RateLimit-Limit")); err == nil {
			b.limit = limit
		}
	case "search":
		if headers.Get("X-RateLimit-Remaining") == "0" {
			b.searchReset = goalReset(headers, time.Minute, cmp.Or(b.clock, clock.Real()))
		}
	}
}

func goalReset(headers http.Header, window time.Duration, c clock.Clock) time.Time {
	reset, err := strconv.ParseInt(headers.Get("X-RateLimit-Reset"), 10, 64)
	if err != nil {
		return c.Now().Add(window)
	}
	return time.Unix(reset, 0)
}

func (b *goalBudget) hold(path string) (reset time.Time, held bool) {
	if b == nil {
		return time.Time{}, false
	}
	if !strings.HasPrefix(path, goalSearchPath) {
		return b.coreReset, b.remaining >= 0 && b.remaining <= goalBudgetFloor
	}
	return b.searchReset, !b.searchReset.IsZero()
}

func (b *goalBudget) pace(ctx context.Context, path string) (held bool, err error) {
	if b == nil {
		return false, nil
	}
	if b.limit > 0 && b.limit <= goalBudgetFloor {
		return false, fmt.Errorf("GitHub's core budget for this token is %d calls an hour, not more than the %d kept for other sessions", b.limit, goalBudgetFloor)
	}
	reset, held := b.hold(path)
	if !held {
		return false, nil
	}
	if err := goalWait(ctx, cmp.Or(b.clock, clock.Real()), reset); err != nil {
		return true, err
	}
	if strings.HasPrefix(path, goalSearchPath) {
		b.searchReset = time.Time{}
	}
	return true, nil
}

func goalSendAt(reset, now time.Time) time.Time {
	if reset.Before(now) {
		reset = now
	}
	return reset.Add(time.Second)
}

func goalWait(ctx context.Context, c clock.Clock, reset time.Time) error {
	now := c.Now()
	return c.Sleep(ctx, goalSendAt(reset, now).Sub(now))
}

func (b *goalBudget) refused(resp *http.Response) bool {
	if b == nil || (resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusTooManyRequests) || resp.Header.Get("X-RateLimit-Remaining") != "0" {
		return false
	}
	switch resp.Header.Get("X-RateLimit-Resource") {
	case "", "core", "search":
		return true
	}
	return false
}

const goalTokenRenewal = 50 * time.Minute

func (c *apiClient) renewToken(ctx context.Context) error {
	out, err := exec.CommandContext(ctx, "sh", "-c", c.tokenCommand).Output()
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return fmt.Errorf("--github-token-command exited %d", exit.ExitCode())
		}
		return errors.New("--github-token-command did not start")
	}
	token := strings.TrimSpace(string(out))
	if token == "" || strings.ContainsAny(token, " \t\r\n") {
		return errors.New("--github-token-command printed no token")
	}
	c.githubToken, c.tokenRenewAt = token, cmp.Or(c.clock, clock.Real()).Now().Add(goalTokenRenewal)
	return nil
}
