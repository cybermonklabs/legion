package main

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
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
		// A staging tree's CI is a merge-bot staging dispatch of ci.yaml on its staging ref; ci.yaml
		// runs on no push, so a push slice would hold none.
		for _, event := range []string{"workflow_dispatch", "merge_group"} {
			rows, err := c.goalRunSlice(ctx, repo, event, start, until)
			if err != nil {
				return nil, err
			}
			for _, run := range rows {
				if run.Event != event {
					return nil, fmt.Errorf("ci.yaml %s slice returned another event", event)
				}
				if event == "workflow_dispatch" && !stagingRef.MatchString(run.HeadBranch) {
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
	query := url.Values{"event": {event}, "created": {start.UTC().Format(time.RFC3339) + ".." + end.Add(-time.Second).UTC().Format(time.RFC3339)}, "per_page": {"100"}}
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
			return nil, fmt.Errorf("ci.yaml %s run slice %s has %d runs at GitHub's 1000-result limit", event, start.UTC().Format(time.RFC3339), *response.Total)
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
