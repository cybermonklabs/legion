package main

import (
	"context"
	"fmt"
	"net/url"
	"time"
)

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

func (c *apiClient) goalRunSlice(ctx context.Context, repo, event string, start, end time.Time) ([]workflowRun, error) {
	query := url.Values{"created": {start.UTC().Format(time.RFC3339) + ".." + end.Add(-time.Second).UTC().Format(time.RFC3339)}, "event": {event}}
	source := fmt.Sprintf("ci.yaml %s run slice %s", event, start.UTC().Format(time.RFC3339))
	runs, err := pageListOf[workflowRun](ctx, c, listRead{source: source, key: "workflow_runs", limit: githubResultLimit}, "/repos/"+repo+"/actions/workflows/ci.yaml/runs?"+query.Encode())
	if err != nil {
		return nil, err
	}
	if _, repeated := uniqueBy("workflow_runs", runs, func(run workflowRun) int64 { return run.ID }); len(repeated) > 0 {
		return nil, fmt.Errorf("%s has a duplicate run id %s", source, repeated[0].scope)
	}
	for _, run := range runs {
		if run.ID <= 0 {
			return nil, fmt.Errorf("%s has an unreadable run id", source)
		}
	}
	return runs, nil
}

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
