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
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/githubrate"
)

var errGitHubRedirectOrigin = errors.New("refusing GitHub's redirect to another origin")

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
		resp, err := client.Do(req)
		if err != nil {
			return nil, "", requestFailed(method, req.URL.Path, err)
		}
		c.budget.note(resp.Header)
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
			whole := readErr == nil && len(raw) <= errorBodyLimit
			if !whole {
				raw = nil
			}
			_ = json.Unmarshal(raw, &answer)
			_ = resp.Body.Close()
			if c.budget.refused(resp.StatusCode, resp.Header, raw, whole) || c.verdictBudget.retry(resp.StatusCode, resp.Header, raw, whole, &secondary) {
				continue
			}
			return nil, "", &statusError{method: method, path: req.URL.Path, status: resp.StatusCode, message: answer.Message, body: raw}
		}
		c.verdictBudget.observe(resp.Header)
		return resp, req.URL.Path, nil
	}
}

const goalBudgetFloor = 5000

const goalSearchPath = "/search/issues"

type goalBudget struct {
	remaining, limit int
	coreReset        time.Time
	searchReset      time.Time
	// held is when the hold of the last answer refused for a rate limit ends (refused): pace sends
	// nothing before it.
	held  time.Time
	clock clock.Clock
}

// note reads the remaining count and the reset of each answer, a 2xx's among them, for the run's
// pacing alone (pace): it classifies no answer, which refused does by the shared rule.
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

func (b *goalBudget) pace(ctx context.Context, path string) (held bool, err error) {
	if b == nil {
		return false, nil
	}
	if b.limit > 0 && b.limit <= goalBudgetFloor {
		return false, fmt.Errorf("GitHub's core budget for this token is %d calls an hour, not more than the %d kept for other sessions", b.limit, goalBudgetFloor)
	}
	clk := cmp.Or(b.clock, clock.Real())
	if !b.held.IsZero() {
		if err := goalWait(ctx, clk, b.held); err != nil {
			return true, err
		}
		b.held, held = time.Time{}, true
	}
	if !strings.HasPrefix(path, goalSearchPath) {
		if b.remaining >= 0 && b.remaining <= goalBudgetFloor {
			return true, goalWait(ctx, clk, b.coreReset)
		}
		return held, nil
	}
	if b.searchReset.IsZero() {
		return held, nil
	}
	if err := goalWait(ctx, clk, b.searchReset); err != nil {
		return true, err
	}
	b.searchReset = time.Time{}
	return true, nil
}

func goalWait(ctx context.Context, c clock.Clock, reset time.Time) error {
	return c.Sleep(ctx, max(reset.Sub(c.Now()), 0)+time.Second)
}

// refused says whether GitHub refused the request for a rate limit, read from the answer's status,
// headers and body (whole is whether body is all GitHub sent) by the shared hold rule
// (githubrate.HoldOf), as every other GitHub client of the module reads it: a 429 whatever its
// headers say, and a 403 or a 422 by its message and its rate headers. It holds every request
// after it until that hold ends (pace), and respond sends the request again.
func (b *goalBudget) refused(status int, headers http.Header, body []byte, whole bool) bool {
	if b == nil {
		return false
	}
	now := cmp.Or(b.clock, clock.Real()).Now()
	kind, wait := githubrate.HoldOf(status, headers, body, whole, now)
	if kind == githubrate.NoLimit {
		return false
	}
	if until := now.Add(wait); until.After(b.held) {
		b.held = until
	}
	return true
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
