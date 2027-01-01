package main

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"time"

	"github.com/sjawhar/envoy/checknames"
)

func (c *apiClient) shadowStagings(ctx context.Context, r *buildShadowRecord) []shadowStaging {
	r.StagingDays, r.Stagings = []string{}, []shadowStaging{}
	var listed []shadowStaging
	seen := map[string]bool{}
	for i := range shadowDays {
		date := utcDay(r.ReadAt).AddDate(0, 0, -i).Format(time.DateOnly)
		rows, err := c.shadowStagingDay(ctx, r.Repo, date)
		if err != nil {
			if r.StagingDayErrors == nil {
				r.StagingDayErrors = map[string]string{}
			}
			r.StagingDayErrors[date] = err.Error()
			continue
		}
		r.StagingDays = append(r.StagingDays, date)
		for _, s := range rows {
			if !seen[s.ID] {
				seen[s.ID] = true
				listed = append(listed, s)
			}
		}
	}
	for _, s := range listed {
		// A staging named by its id is kept wherever it is, so that the check can tell its commit.
		if s.SHA == r.Group || s.SHA == r.Planted || s.ID != "" && (s.ID == r.GroupStaging || s.ID == r.PlantedStaging) {
			s.MainRuns = nil
			r.Stagings = append(r.Stagings, s)
		}
	}
	return listed
}

func (c *apiClient) shadowStagingDay(ctx context.Context, repo, date string) ([]shadowStaging, error) {
	raw, err := c.dispatchDayRaw(ctx, "staging", repo, date)
	if err != nil {
		return nil, err
	}
	rows, g := readStagingRows("Dispatch staging for "+date, raw, func(s shadowStaging) string { return s.ID })
	if len(g) != 0 {
		return nil, buildReadError(g)
	}
	for i := range rows {
		rows[i].Tester = stagingTester(rows[i].Tester)
	}
	return rows, nil
}

func shadowGroupDays(s shadowStaging) []string {
	start := utcDay(s.StartedAt)
	return []string{start.AddDate(0, 0, -1).Format(time.DateOnly), start.Format(time.DateOnly)}
}

func readShadowDays[T any](ctx context.Context, repo string, days []string, read func(context.Context, string, string) ([]T, error), id func(T) string) ([]T, []string, map[string]string) {
	rows, readDays, seen := []T{}, []string{}, map[string]bool{}
	var errs map[string]string
	for _, day := range days {
		got, err := read(ctx, repo, day)
		if err != nil {
			if errs == nil {
				errs = map[string]string{}
			}
			errs[day] = err.Error()
			continue
		}
		readDays = append(readDays, day)
		for _, row := range got {
			if id != nil && seen[id(row)] {
				continue
			}
			if id != nil {
				seen[id(row)] = true
			}
			rows = append(rows, row)
		}
	}
	return rows, readDays, errs
}

func (c *apiClient) shadowGroupDay(ctx context.Context, repo, date string) ([]shadowGroup, error) {
	raw, err := c.dispatchDayRaw(ctx, "groups", repo, date)
	if err != nil {
		return nil, err
	}
	view, g := decodeStrict[struct {
		Groups []shadowGroup `json:"groups"`
	}]("Dispatch groups for "+date, raw, false)
	if len(g) != 0 {
		return nil, buildReadError(g)
	}
	return view.Groups, nil
}

func (c *apiClient) shadowJournalDay(ctx context.Context, repo, date string) ([]dispatchJournalEntry, error) {
	raw, err := c.dispatchDayRaw(ctx, "journal", repo, date)
	if err != nil {
		return nil, err
	}
	rows, g := readDispatchJournal("Dispatch merge journal of "+repo+" for "+date, raw)
	if len(g) != 0 {
		return nil, buildReadError(g)
	}
	return rows, nil
}

func (c *apiClient) mergeBotRuns(ctx context.Context, repo, head string) ([]shadowCheckRun, error) {
	query := url.Values{"check_name": {checknames.MergeBotCheck}, "filter": {"all"}}
	path := "/repos/" + repo + "/commits/" + url.PathEscape(head) + "/check-runs?" + query.Encode()
	read, err := c.readListPages(ctx, listRead{source: checknames.MergeBotCheck + " check runs at " + head, key: "check_runs", limit: githubResultLimit}, path)
	if err != nil {
		return nil, err
	}
	runs, g := listRows[shadowCheckRun](read, false)
	if len(g) != 0 {
		return nil, buildReadError(g)
	}
	return runs, nil
}

func (c *apiClient) windowActionsRuns(ctx context.Context, repo string, since, until time.Time) ([]shadowWindowRun, error) {
	first, last := since.Truncate(time.Second), until.Add(-time.Nanosecond).Truncate(time.Second)
	if !until.After(since) || last.Before(first) {
		return []shadowWindowRun{}, nil
	}
	created := first.UTC().Format(time.RFC3339) + ".." + last.UTC().Format(time.RFC3339)
	path := "/repos/" + repo + "/actions/runs?" + url.Values{"created": {created}}.Encode()
	pages, err := c.readListPages(ctx, listRead{source: "workflow runs created " + created, key: "workflow_runs", limit: githubResultLimit}, path)
	if err != nil {
		return nil, err
	}
	if pages.Total != nil && *pages.Total >= githubResultLimit {
		mid := since.Add(until.Sub(since) / 2).Truncate(time.Second)
		if !mid.After(since) {
			return nil, fmt.Errorf("GitHub %s: total_count is %d, at GitHub's %d-result limit within one second", pages.Source, *pages.Total, githubResultLimit)
		}
		first, err := c.windowActionsRuns(ctx, repo, since, mid)
		if err != nil {
			return nil, err
		}
		second, err := c.windowActionsRuns(ctx, repo, mid, until)
		return append(first, second...), err
	}
	runs, g := listRows[shadowWindowRun](pages, false)
	if len(g) != 0 {
		return nil, buildReadError(g)
	}
	for _, run := range runs {
		if run.ID <= 0 || run.Path == "" {
			return nil, fmt.Errorf("GitHub %s: an Actions run has no ID or workflow path", pages.Source)
		}
	}
	return runs, nil
}

func acceptedBuild(b *buildService) bool {
	return b != nil && b.Result != nil && (b.Result.Outcome == "passed" || b.Result.Outcome == "failed")
}

func bepFailedLabels(bep *bepRead) []string {
	if bep == nil {
		return nil
	}
	var failed []string
	for label, status := range bepStatuses(bep) {
		if _, unbuilt := bep.Failed[label]; unbuilt || status != "PASSED" && status != "FLAKY" {
			failed = append(failed, label)
		}
	}
	slices.Sort(failed)
	return failed
}

func partFailed(part buildPartRead) bool {
	return part.Exit != nil && *part.Exit != 0 && !passedBuildOnly(part) || len(bepFailedLabels(part.BEP)) > 0
}
