package main

import (
	"bytes"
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

func (c *apiClient) request(ctx context.Context, method, path string, body any) ([]byte, http.Header, error) {
	canRenew := true
	for {
		held, err := c.budget.pace(ctx, path)
		if err != nil {
			return nil, nil, err
		}
		if c.tokenCommand != "" && (held || !time.Now().Before(c.tokenRenewAt)) {
			if err := c.renewToken(ctx); err != nil {
				return nil, nil, err
			}
		}
		var reader io.Reader
		if body != nil {
			b, err := json.Marshal(body)
			if err != nil {
				return nil, nil, err
			}
			reader = bytes.NewReader(b)
		}
		u := path
		if !strings.HasPrefix(u, "https://") && !strings.HasPrefix(u, "http://") {
			u = c.github + path
		}
		req, err := http.NewRequestWithContext(ctx, method, u, reader)
		if err != nil {
			return nil, nil, fmt.Errorf("GitHub request URL is invalid")
		}
		if c.githubToken != "" {
			req.Header.Set("Authorization", "Bearer "+c.githubToken)
		}
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := c.http.Do(req)
		if err != nil {
			return nil, nil, fmt.Errorf("GitHub %s %s: request failed", method, req.URL.Path)
		}
		c.budget.note(resp.Header)
		if c.budget.refused(resp) {
			_ = resp.Body.Close()
			continue
		}
		if resp.StatusCode == http.StatusUnauthorized && c.tokenCommand != "" {
			_ = resp.Body.Close()
			if !canRenew {
				return nil, nil, fmt.Errorf("GitHub %s %s: HTTP 401 again with the new token --github-token-command gave (exit 0)", method, req.URL.Path)
			}
			if err := c.renewToken(ctx); err != nil {
				return nil, nil, err
			}
			canRenew = false
			continue
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			var answer struct {
				Message string `json:"message"`
			}
			_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&answer)
			return nil, nil, &statusError{method: method, path: req.URL.Path, status: resp.StatusCode, message: answer.Message}
		}
		b, err := io.ReadAll(io.LimitReader(resp.Body, inputLimit+1))
		if err != nil || len(b) > inputLimit {
			return nil, nil, fmt.Errorf("GitHub %s: response unreadable or exceeds %d bytes", req.URL.Path, inputLimit)
		}
		return b, resp.Header, nil
	}
}

// goalBudgetFloor reserves this many calls of the GitHub App's shared hourly REST core budget.
const goalBudgetFloor = 5000

const goalSearchPath = "/search/issues"

// goalBudget remembers separate reset times for GitHub's core and search budgets. A nil budget
// never holds a request. remaining is -1 and limit 0 until a core response names them.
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

// pace also refuses a token whose limit is too small to ever spend a call above the core floor.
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

// GitHub names resets in whole seconds on its own clock. Keep one second of slack even when this
// machine's clock already reads past the reset.
func goalWait(ctx context.Context, reset time.Time) error {
	timer := time.NewTimer(max(time.Until(reset), 0) + time.Second)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// Other clients can spend the shared budget before this client observes the last available call.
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

// GitHub App installation tokens expire after an hour. Renew ten minutes before that.
const goalTokenRenewal = 50 * time.Minute

// renewToken does not print command output, including when the command fails.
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
