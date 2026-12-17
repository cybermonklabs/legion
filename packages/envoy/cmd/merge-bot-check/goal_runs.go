package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// errGoalRunsCapped is a run slice at GitHub's 1000-result limit, whose runs cannot all be read.
var errGoalRunsCapped = errors.New("at GitHub's 1000-result limit")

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

// goalAllRuns lists every ci.yaml run created from from to end, end excluded, whatever its event
// (pull requests, pushes, merge groups, the bot's staging pushes), for the runner job-minutes: a
// day at a time, and a slice at GitHub's 1000-result limit read again as two halves, down to a
// minute, so a busy day is read whole rather than refused.
func (c *apiClient) goalAllRuns(ctx context.Context, repo string, from, end time.Time) ([]workflowRun, error) {
	var runs []workflowRun
	seen := map[int64]bool{}
	var list func(start, until time.Time) error
	list = func(start, until time.Time) error {
		rows, err := c.goalRunSlice(ctx, repo, "", start, until)
		if errors.Is(err, errGoalRunsCapped) && until.Sub(start) > time.Minute {
			half := start.Add(until.Sub(start) / 2).Truncate(time.Second)
			if err := list(start, half); err != nil {
				return err
			}
			return list(half, until)
		}
		if err != nil {
			return err
		}
		for _, run := range rows {
			if seen[run.ID] {
				return fmt.Errorf("ci.yaml run %d appears in multiple time slices", run.ID)
			}
			seen[run.ID] = true
			runs = append(runs, run)
		}
		return nil
	}
	for start := from; start.Before(end); start = start.Add(24 * time.Hour) {
		until := start.Add(24 * time.Hour)
		if until.After(end) {
			until = end
		}
		if err := list(start, until); err != nil {
			return nil, err
		}
	}
	return runs, nil
}

// goalRunSlice lists the ci.yaml runs of event created from start to end, end excluded, or of every
// event where event is empty. A slice at GitHub's 1000-result limit is errGoalRunsCapped.
func (c *apiClient) goalRunSlice(ctx context.Context, repo, event string, start, end time.Time) ([]workflowRun, error) {
	query := url.Values{"created": {start.UTC().Format(time.RFC3339) + ".." + end.Add(-time.Second).UTC().Format(time.RFC3339)}, "per_page": {"100"}}
	if event != "" {
		query.Set("event", event)
	} else {
		event = "every-event"
	}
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
			return nil, fmt.Errorf("ci.yaml %s run slice %s has %d runs, %w", event, start.UTC().Format(time.RFC3339), *response.Total, errGoalRunsCapped)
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

// mergedPullRequests numbers GitHub's pull requests merged from from to end, end excluded. Each
// search covers at most one day: searchPRs refuses a search past GitHub's 1000-result cap, so a
// day at the cap is a refusal, never a partial population.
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
// session shares, that goal's GitHub reads leave to the others: they stop once a core response's
// X-RateLimit-Remaining says fewer calls remain.
const goalBudgetFloor = 5000

// goalSearchPath is the path of goal's GitHub searches, which spend the search budget: 30 calls a
// minute that every session on the identity shares, apart from the core budget.
const goalSearchPath = "/search/issues"

// goalBudget is the shared rate budget the GitHub responses name. remaining is the core budget's
// calls left as the latest core response named them, -1 until one names them. collectGoal sets one
// on its client (apiClient.budget), which notes each GitHub response and stops each GitHub request
// once the core budget is spent: the merged searches, the pull-request facts, the run slices, the
// main records' publications, each landed commit's tree, evidence run, jobs, artifacts and
// downloads, and the job-minutes reads. searchReset, when set, is the reset of the search budget
// the latest search response said was spent: the next search waits for it rather than being
// refused. A nil budget never stops or waits.
type goalBudget struct {
	remaining   int
	searchReset time.Time
}

// note keeps the calls left that a response of the core budget names, one whose
// X-RateLimit-Resource is core or that names no resource, and the reset of a search budget a search
// response says is spent, a minute on when the response names no readable reset. Another resource's
// calls left are not the core budget's: a search response names the search budget's, 30 at most.
func (b *goalBudget) note(headers http.Header) {
	if b == nil {
		return
	}
	switch headers.Get("X-RateLimit-Resource") {
	case "", "core":
		if remaining, err := strconv.Atoi(headers.Get("X-RateLimit-Remaining")); err == nil {
			b.remaining = remaining
		}
	case "search":
		if headers.Get("X-RateLimit-Remaining") == "0" {
			reset, err := strconv.ParseInt(headers.Get("X-RateLimit-Reset"), 10, 64)
			b.searchReset = time.Unix(reset, 0)
			if err != nil {
				b.searchReset = time.Now().Add(time.Minute)
			}
		}
	}
}

// spent is an error once the remaining budget is under goalBudgetFloor.
func (b *goalBudget) spent() error {
	if b != nil && b.remaining >= 0 && b.remaining < goalBudgetFloor {
		return fmt.Errorf("stopped: GitHub's rate budget has %d calls left, under the %d kept for other sessions", b.remaining, goalBudgetFloor)
	}
	return nil
}

// pace holds a search to path while the search budget is spent, until a second after its reset,
// since GitHub names the reset in whole seconds of its own clock; other requests go at once.
func (b *goalBudget) pace(ctx context.Context, path string) error {
	if b == nil || b.searchReset.IsZero() || !strings.HasPrefix(path, goalSearchPath) {
		return nil
	}
	timer := time.NewTimer(time.Until(b.searchReset) + time.Second)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
	}
	b.searchReset = time.Time{}
	return nil
}

// refused reports whether GitHub refused a request because the search budget was spent: a 403 or
// 429 of the search resource with no call left. Other sessions on the identity spend the same
// budget, so a search can find it spent with no response of goal's saying so; the request is sent
// again once pace has waited for the reset.
func (b *goalBudget) refused(resp *http.Response) bool {
	return b != nil && (resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests) &&
		resp.Header.Get("X-RateLimit-Resource") == "search" && resp.Header.Get("X-RateLimit-Remaining") == "0"
}

// goalRunJobs reads the jobs of every attempt of each run, for job-minutes. A run whose jobs cannot
// be read, or are not read because the budget is spent, keeps the error; job-minutes gate nothing,
// so the collection goes on.
func (c *apiClient) goalRunJobs(ctx context.Context, repo string, runs []workflowRun) []goalRunJobs {
	read := make([]goalRunJobs, 0, len(runs))
	for _, run := range runs {
		jobs, err := c.goalJobs(ctx, repo, run.ID)
		row := goalRunJobs{Run: run.ID, Jobs: jobs}
		if err != nil {
			row = goalRunJobs{Run: run.ID, ReadError: err.Error()}
		}
		read = append(read, row)
	}
	return read
}

// goalReadJobWeek reads the jobs of every ci.yaml run created from from to end, end excluded
// (goalAllRuns), for that week's runner job-minutes. A listing that cannot be read leaves the
// week's job-minutes UNKNOWN; they gate nothing, so the collection goes on.
func (c *apiClient) goalReadJobWeek(ctx context.Context, repo string, from, end time.Time) goalJobWeek {
	week := goalJobWeek{From: from, Runs: []goalRunJobs{}}
	runs, err := c.goalAllRuns(ctx, repo, from, end)
	if err != nil {
		week.ReadError = err.Error()
		return week
	}
	week.Runs = c.goalRunJobs(ctx, repo, runs)
	return week
}

// goalJobs reads one run's jobs of every attempt, page by page. A refusal is an error, never an
// empty list, and so is a list that ends short of its total_count.
func (c *apiClient) goalJobs(ctx context.Context, repo string, run int64) ([]goalJob, error) {
	var jobs []goalJob
	for page := 1; ; page++ {
		b, headers, err := c.request(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/actions/runs/%d/jobs?filter=all&per_page=100&page=%d", repo, run, page), nil)
		if err != nil {
			return nil, err
		}
		var response struct {
			Total *int      `json:"total_count"`
			Jobs  []goalJob `json:"jobs"`
		}
		if err := json.Unmarshal(b, &response); err != nil || response.Jobs == nil {
			return nil, fmt.Errorf("run %d jobs: invalid page", run)
		}
		jobs = append(jobs, response.Jobs...)
		if !strings.Contains(headers.Get("Link"), `rel="next"`) {
			if response.Total != nil && *response.Total != len(jobs) {
				return nil, fmt.Errorf("run %d jobs: read %d of %d", run, len(jobs), *response.Total)
			}
			return jobs, nil
		}
		if len(response.Jobs) == 0 {
			return nil, fmt.Errorf("run %d jobs: an empty page claims a next page", run)
		}
	}
}
