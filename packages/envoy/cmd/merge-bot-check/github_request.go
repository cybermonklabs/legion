package main

import (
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
	for {
		held, err := c.budget.pace(ctx, strings.TrimPrefix(path, c.github))
		if err != nil {
			return nil, "", err
		}
		if c.tokenCommand != "" && (held || !time.Now().Before(c.tokenRenewAt)) {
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
		if c.budget.refused(resp) {
			_ = resp.Body.Close()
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
			return nil, "", &statusError{method: method, path: req.URL.Path, status: resp.StatusCode, message: answer.Message, body: raw}
		}
		return resp, req.URL.Path, nil
	}
}

const goalBudgetFloor = 5000

const goalSearchPath = "/search/issues"

type goalBudget struct {
	remaining, limit int
	coreReset        time.Time
	searchReset      time.Time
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
		b.remaining, b.coreReset = remaining, goalReset(headers, time.Hour)
		if limit, err := strconv.Atoi(headers.Get("X-RateLimit-Limit")); err == nil {
			b.limit = limit
		}
	case "search":
		if headers.Get("X-RateLimit-Remaining") == "0" {
			b.searchReset = goalReset(headers, time.Minute)
		}
	}
}

func goalReset(headers http.Header, window time.Duration) time.Time {
	reset, err := strconv.ParseInt(headers.Get("X-RateLimit-Reset"), 10, 64)
	if err != nil {
		return time.Now().Add(window)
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
	if !strings.HasPrefix(path, goalSearchPath) {
		if b.remaining >= 0 && b.remaining <= goalBudgetFloor {
			return true, goalWait(ctx, b.coreReset)
		}
		return false, nil
	}
	if b.searchReset.IsZero() {
		return false, nil
	}
	if err := goalWait(ctx, b.searchReset); err != nil {
		return true, err
	}
	b.searchReset = time.Time{}
	return true, nil
}

// goalSleep waits out a rate-limit reset. A test replaces it, so the wait costs no real time
// while the pacing it exercises stays the same.
var goalSleep = func(ctx context.Context, wait time.Duration) error {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func goalWait(ctx context.Context, reset time.Time) error {
	return goalSleep(ctx, max(time.Until(reset), 0)+time.Second)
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
	c.githubToken, c.tokenRenewAt = token, time.Now().Add(goalTokenRenewal)
	return nil
}
