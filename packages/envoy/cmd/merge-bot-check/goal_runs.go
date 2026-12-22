package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// GitHub caps each filtered Actions query at 1000 results. Keep each query to
// one UTC day and refuse saturated slices rather than judging a partial set.
func (c *apiClient) goalRuns(ctx context.Context, repo string, from, end time.Time) ([]workflowRun, error) {
	var runs []workflowRun
	seen := map[int64]bool{}
	for start := from; start.Before(end); {
		until := start.Add(24 * time.Hour)
		if until.After(end) {
			until = end
		}
		for _, event := range []string{"push", "merge_group"} {
			rows, err := c.goalRunSlice(ctx, repo, event, start, until)
			if err != nil {
				return nil, err
			}
			for _, run := range rows {
				if run.Event != event {
					return nil, fmt.Errorf("ci.yaml %s slice returned another event", event)
				}
				if event == "push" && !stagingRef.MatchString(run.HeadBranch) {
					continue
				}
				if seen[run.ID] {
					return nil, fmt.Errorf("ci.yaml run %d appears in multiple time slices", run.ID)
				}
				seen[run.ID] = true
				runs = append(runs, run)
			}
		}
		start = until
	}
	return runs, nil
}

// goalRunSlice lists the ci.yaml runs of event created from start to end, end excluded, and refuses
// a slice at GitHub's 1000-result limit.
func (c *apiClient) goalRunSlice(ctx context.Context, repo, event string, start, end time.Time) ([]workflowRun, error) {
	query := url.Values{"created": {start.UTC().Format(time.RFC3339) + ".." + end.Add(-time.Second).UTC().Format(time.RFC3339)}, "event": {event}, "per_page": {"100"}}
	var runs []workflowRun
	seen := map[int64]bool{}
	total := -1
	for page := 1; ; page++ {
		query.Set("page", strconv.Itoa(page))
		var response struct {
			Total *int          `json:"total_count"`
			Runs  []workflowRun `json:"workflow_runs"`
		}
		if err := c.get(ctx, "/repos/"+repo+"/actions/workflows/ci.yaml/runs?"+query.Encode(), &response); err != nil {
			return nil, err
		}
		if response.Total == nil || *response.Total < 0 {
			return nil, fmt.Errorf("ci.yaml %s run slice has no readable total_count", event)
		}
		if *response.Total >= 1000 {
			return nil, fmt.Errorf("ci.yaml %s run slice %s has %d runs, at GitHub's 1000-result limit", event, start.UTC().Format(time.RFC3339), *response.Total)
		}
		if total < 0 {
			total = *response.Total
		} else if total != *response.Total {
			return nil, fmt.Errorf("ci.yaml %s run slice total changed while reading", event)
		}
		for _, run := range response.Runs {
			if run.ID <= 0 || seen[run.ID] {
				return nil, fmt.Errorf("ci.yaml %s run slice has an unreadable or duplicate run id", event)
			}
			seen[run.ID] = true
			runs = append(runs, run)
		}
		if len(runs) > total {
			return nil, fmt.Errorf("ci.yaml %s run slice exceeds its total_count", event)
		}
		if len(runs) == total {
			return runs, nil
		}
		if len(response.Runs) == 0 {
			return nil, fmt.Errorf("ci.yaml %s run slice enumerated %d of %d runs", event, len(runs), total)
		}
	}
}

// mergedPullRequests numbers GitHub's pull requests merged from from to end, end excluded, whatever
// their base: main's first-parent history, not the base, says which merged into main. Each search
// covers at most one day: searchPRs refuses a search past GitHub's 1000-result cap, so a day at the
// cap is a refusal, never a partial population.
func (c *apiClient) mergedPullRequests(ctx context.Context, repo string, from, end time.Time) ([]int, error) {
	const searchTime = "2006-01-02T15:04:05-07:00"
	var numbers []int
	seen := map[int]bool{}
	for start := from; start.Before(end); {
		until := start.Add(24 * time.Hour)
		if until.After(end) {
			until = end
		}
		prs, err := c.searchPRs(ctx, repo, "is:merged merged:"+start.UTC().Format(searchTime)+".."+until.Add(-time.Second).UTC().Format(searchTime))
		if err != nil {
			return nil, err
		}
		for _, pr := range prs {
			if pr.Number <= 0 || seen[pr.Number] {
				return nil, fmt.Errorf("merged pull-request search has an unreadable or repeated number %d", pr.Number)
			}
			seen[pr.Number] = true
			numbers = append(numbers, pr.Number)
		}
		start = until
	}
	return numbers, nil
}

// goalBudgetFloor is the part of the GitHub App installation's hourly core budget, which every
// session shares, that goal's GitHub reads leave to the others: once a core response's
// X-RateLimit-Remaining says this many calls or fewer remain, the next core read waits for the core
// budget's reset, so the run never takes the budget below it.
const goalBudgetFloor = 5000

// goalSearchPath is the path of goal's GitHub searches, which spend the search budget: 30 calls a
// minute that every session on the identity shares, apart from the core budget.
const goalSearchPath = "/search/issues"

// goalBudget is the shared rate budget the GitHub responses name. remaining, limit and coreReset
// are the core budget's calls left, hourly limit and reset as the latest core response named them;
// remaining is -1 and limit 0 until one names them. collectGoal sets one on its client
// (apiClient.budget), which notes each GitHub response and holds each core read while the core
// budget is at goalBudgetFloor or under it: each commit's commits/pulls answer, the pull-request
// facts, the run slices, the main records' publications, and each landed commit's tree, evidence
// run, jobs, artifacts and downloads. GraphQL's stack reads spend GitHub's separate GraphQL budget,
// which goal does not note. searchReset, when set, is the reset of the search budget the latest
// search response said was spent: the next search waits for it rather than being refused. A nil
// budget never holds.
type goalBudget struct {
	remaining, limit int
	coreReset        time.Time
	searchReset      time.Time
}

// note keeps the calls left, the limit and the reset that a response of the core budget names, one
// whose X-RateLimit-Resource is core or that names no resource, and the reset of a search budget a
// search response says is spent. Another resource's calls left are not the core budget's: a search
// response names the search budget's, 30 at most.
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

// goalReset is the reset a response names, or window from now, the budget's own window, where it
// names none that can be read.
func goalReset(headers http.Header, window time.Duration) time.Time {
	reset, err := strconv.ParseInt(headers.Get("X-RateLimit-Reset"), 10, 64)
	if err != nil {
		return time.Now().Add(window)
	}
	return time.Unix(reset, 0)
}

// pace holds a request to path while a budget it spends is spent: a core read while the core budget
// is at goalBudgetFloor or under it, and a search while the search budget is spent, each until a
// second after that budget's reset (goalWait); held reports a hold. A token whose core limit is the
// floor or less never has calls above the floor, so its next request is refused rather than held for
// ever.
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

// goalWait waits until a second after reset, and a second at least: GitHub names a reset in whole
// seconds of its own clock, and a reset already past by this clock has not always passed by
// GitHub's.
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

// refused reports whether GitHub refused a request because a budget was spent: a 403 or 429 with no
// call left, of the search budget or of the core budget (core, or no resource named). Other
// sessions on the identity spend the same budgets, so a request can find one spent with no
// response of goal's saying so; it is sent again once pace has waited for the reset.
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

// goalTokenRenewal is how long goal uses a token from --github-token-command before it takes a new
// one: ten minutes short of the hour a GitHub App installation token lasts
// (https://docs.github.com/en/apps/creating-github-apps/authenticating-with-a-github-app/generating-an-installation-access-token-for-a-github-app).
const goalTokenRenewal = 50 * time.Minute

// renewToken runs the token command (apiClient.tokenCommand, goal's --github-token-command) and
// takes what it prints, trimmed, as the GitHub token of the next requests, until goalTokenRenewal
// later. What it prints is never logged, recorded or shown: a command that fails, or prints no
// single token, is an error naming its exit alone, and the token stays as it was.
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
