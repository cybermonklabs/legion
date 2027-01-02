package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

func collectVerdictTime(ctx context.Context, c *apiClient, o options, r *verdictTimeRecord) error {
	r.Repo, r.Day, r.verdictTimeTarget = o.repo, o.day, o.verdictTime
	day, _ := time.Parse(time.DateOnly, o.day)
	manifest, digest, err := readVerdictSourceManifest(o.sourceManifest, r.Repo, r.Day)
	if r.readOK(err) {
		r.SourceManifest = manifest
		r.SourceManifestPath, r.SourceManifestSHA256 = o.sourceManifest, digest
	}
	if r.Branch == "" {
		// No --branch: the bot merges into the repository's default branch. Without it the
		// day's pushes and required checks cannot be read, so the read stops here.
		branch, err := c.verdictDefaultBranch(ctx, r.Repo)
		if !r.readOK(err) {
			return nil
		}
		r.Branch = branch
	}
	c.collectVerdictGitHub(ctx, r, day)
	c.collectVerdictDispatch(ctx, r, day)
	return nil
}

func (c *apiClient) verdictDefaultBranch(ctx context.Context, repo string) (string, error) {
	var answer struct {
		DefaultBranch string `json:"default_branch"`
	}
	if err := c.get(ctx, "/repos/"+repo, &answer); err != nil {
		return "", err
	}
	if validBranch(answer.DefaultBranch) != nil {
		return "", fmt.Errorf("GitHub /repos/%s names no default branch", repo)
	}
	return answer.DefaultBranch, nil
}

func (r *verdictTimeRecord) readOK(err error) bool {
	if err != nil {
		r.ReadErrors = append(r.ReadErrors, err.Error())
	}
	return err == nil
}

func verdictDayQuery(repo string, day time.Time) url.Values {
	return url.Values{"repo": {repo}, "day": {day.Format(time.DateOnly)}}
}

func (c *apiClient) collectVerdictDispatch(ctx context.Context, r *verdictTimeRecord, day time.Time) {
	decisions := []journalRow{}
	for _, offset := range []int{-1, 0, 1} {
		rows, err := dispatchList[journalRow](ctx, c, "merge-window/decisions", verdictDayQuery(r.Repo, day.AddDate(0, 0, offset)), "events")
		if !r.readOK(err) {
			decisions = nil
			break
		}
		decisions = append(decisions, rows...)
	}
	r.Decisions = decisions
	if changes, err := dispatchList[designGateChange](ctx, c, "design-gate-changes", url.Values{"day": {r.Day}}, "changes"); r.readOK(err) {
		r.DesignGateChanges = changes
	}
	if changes, err := dispatchList[workflowChange](ctx, c, "workflow-changes", url.Values{"day": {r.Day}}, "changes"); r.readOK(err) {
		r.WorkflowChanges = changes
	}
	adjacent := []workflowChange{}
	for _, offset := range []int{-1, 1} {
		changes, err := dispatchList[workflowChange](ctx, c, "workflow-changes", url.Values{"day": {day.AddDate(0, 0, offset).Format(time.DateOnly)}}, "changes")
		if !r.readOK(err) {
			adjacent = nil
			break
		}
		adjacent = append(adjacent, changes...)
	}
	r.AdjacentWorkflowChanges = adjacent
	if stagings, err := dispatchList[stagingSpan](ctx, c, "merge-bot/staging", verdictDayQuery(r.Repo, day), "stagings"); r.readOK(err) {
		r.StagingsStarted = stagings
	}
	byEnd := verdictDayQuery(r.Repo, day)
	byEnd.Set("by", "ended")
	if stagings, err := dispatchList[stagingSpan](ctx, c, "merge-bot/staging", byEnd, "stagings"); r.readOK(err) {
		r.StagingsEnded = stagings
	}
	byBuild := verdictDayQuery(r.Repo, day)
	byBuild.Set("by", "built")
	if stagings, err := dispatchList[stagingSpan](ctx, c, "merge-bot/staging", byBuild, "stagings"); r.readOK(err) {
		r.StagingsBuilt = stagings
	}
	events, err := c.verdictEvents(ctx, day)
	if !r.readOK(err) {
		return
	}
	r.Events = events
	r.IssueAssociations = map[string][]issuePull{}
	for _, issue := range r.namedIssues() {
		if pulls, err := c.verdictIssuePulls(ctx, issue); r.readOK(err) {
			r.IssueAssociations[issue] = pulls
		}
	}
}

func dispatchList[T any](ctx context.Context, c *apiClient, path string, query url.Values, key string) ([]T, error) {
	var envelope map[string]json.RawMessage
	if err := c.dispatchRead(ctx, path, query, &envelope); err != nil {
		return nil, err
	}
	var list []T
	if raw, ok := envelope[key]; !ok || json.Unmarshal(raw, &list) != nil || list == nil {
		//nolint:staticcheck // ST1005: Dispatch is the service's proper name.
		return nil, fmt.Errorf("Dispatch %s: the answer holds no %s list", path, key)
	}
	return list, nil
}

func (c *apiClient) verdictEvents(ctx context.Context, day time.Time) ([]dispatchEvent, error) {
	const limit = 1000
	type loggedEvent struct {
		ID        int64           `json:"id"`
		IssueKey  *string         `json:"issue_key"`
		Type      string          `json:"type"`
		CreatedAt time.Time       `json:"created_at"`
		Payload   json.RawMessage `json:"payload"`
	}
	end := day.AddDate(0, 0, 1)
	events := []dispatchEvent{}
	query := url.Values{"sort": {"-id"}, "limit": {strconv.Itoa(limit)}}
	for {
		page, err := dispatchList[loggedEvent](ctx, c, "events", query, "items")
		if err != nil {
			return nil, err
		}
		for _, logged := range page {
			event := dispatchEvent{ID: logged.ID, IssueKey: logged.IssueKey, Type: logged.Type, CreatedAt: logged.CreatedAt}
			// An event with no time is kept: the check names it as a time it cannot read.
			if !slices.Contains(journalEventTypes, logged.Type) || !logged.CreatedAt.IsZero() &&
				(logged.CreatedAt.Before(day) || !logged.CreatedAt.Before(end) && logged.Type != attributionEvent) {
				continue
			}
			if err := json.Unmarshal(logged.Payload, &event.Payload); err != nil {
				//nolint:staticcheck // ST1005: Dispatch is the service's proper name.
				return nil, fmt.Errorf("Dispatch event %d: unreadable %s payload", logged.ID, logged.Type)
			}
			if len(event.journalKinds()) > 0 {
				events = append(events, event)
			}
		}
		// An empty page ends the log: it holds no event, or exactly the pages read so far.
		if len(page) == 0 {
			return events, nil
		}
		if oldest := page[len(page)-1].CreatedAt; len(page) < limit || !oldest.IsZero() && oldest.Before(day) {
			return events, nil
		}
		query.Set("before", strconv.FormatInt(page[len(page)-1].ID, 10))
	}
}

func (c *apiClient) collectVerdictGitHub(ctx context.Context, r *verdictTimeRecord, day time.Time) {
	c.verdictBudget = &verdictReadBudget{clock: c.clock}
	end := day.AddDate(0, 0, 1)
	if rulesets, err := c.dayRulesets(ctx, r.Repo, day, end); r.readOK(err) {
		r.Rulesets = rulesets
		// No --merge-bot-app-id: the App is the one the rules take merge-bot from. Rules that
		// take it from more than one App leave it unset, and the check names them.
		if app, err := r.mergeBotApp(day, end); err == nil {
			r.MergeBotAppID = app
		}
	}
	// A push just before the day can share its commit with a push of the day, and a row of either
	// can lie within the join slack of the other: the activity is read from twice the slack before
	// the day.
	since := day.Add(-2 * verdictJoinSlack)
	if activity, err := c.activitySince(ctx, r.Repo, since); r.readOK(err) {
		r.Activity = activity
	}
	numbers, err := c.intervalPullNumbers(ctx, r.Repo, day, end)
	if !r.readOK(err) {
		return
	}
	details := make([]dayPull, len(numbers))
	errs := make([]error, len(numbers))
	parallelVerdictReads(len(numbers), func(i int) {
		details[i], errs[i] = c.dayPull(ctx, r.Repo, numbers[i])
	})
	r.PullRequests = []dayPull{}
	var forks []string
	for i, p := range details {
		if r.readOK(errs[i]) {
			r.PullRequests = append(r.PullRequests, p)
			if p.HeadRepo != "" && !slices.Contains(forks, p.HeadRepo) {
				forks = append(forks, p.HeadRepo)
			}
		}
	}
	forkActivities := make([][]repoActivity, len(forks))
	forkErrors := make([]error, len(forks))
	parallelVerdictReads(len(forks), func(i int) {
		forkActivities[i], forkErrors[i] = c.activitySince(ctx, forks[i], since)
	})
	for i, fork := range forks {
		if r.readOK(forkErrors[i]) {
			if r.HeadActivity == nil {
				r.HeadActivity = make(map[string][]repoActivity)
			}
			r.HeadActivity[fork] = forkActivities[i]
		}
	}
	pullErrors := make([][]string, len(r.PullRequests))
	parallelVerdictReads(len(r.PullRequests), func(i int) {
		pullErrors[i] = c.collectVerdictPull(ctx, r, &r.PullRequests[i], day, end)
	})
	for _, errs := range pullErrors {
		r.ReadErrors = append(r.ReadErrors, errs...)
	}
}

func parallelVerdictReads(count int, read func(int)) {
	const readers = 8
	var active sync.WaitGroup
	var next atomic.Int64
	for range min(count, readers) {
		active.Go(func() {
			for {
				i := int(next.Add(1) - 1)
				if i >= count {
					return
				}
				read(i)
			}
		})
	}
	active.Wait()
}

func (c *apiClient) collectVerdictPull(ctx context.Context, r *verdictTimeRecord, p *dayPull, day, end time.Time) []string {
	var evidence verdictTimeRecord
	path := fmt.Sprintf("/repos/%s/issues/%d/events", r.Repo, p.Number)
	if events, err := pageList[issueEvent](ctx, c, path, ""); evidence.readOK(err) {
		p.IssueEvents = orEmpty(events)
	}
	if reviews, err := pageList[prReview](ctx, c, fmt.Sprintf("/repos/%s/pulls/%d/reviews", r.Repo, p.Number), ""); evidence.readOK(err) {
		p.Reviews = orEmpty(reviews)
	}
	p.CheckRuns = []verdictCheckRun{}
	var read []string
	for _, span := range p.heads(p.pushes(r.activityOf(*p)), day, end) {
		if slices.Contains(read, span.sha) {
			continue
		}
		read = append(read, span.sha)
		runs, err := pageList[verdictCheckRun](ctx, c, fmt.Sprintf("/repos/%s/commits/%s/check-runs?filter=all", r.Repo, span.sha), "check_runs")
		if !evidence.readOK(err) {
			p.CheckRuns = nil
			break
		}
		for _, run := range runs {
			if within(run.CompletedAt, day, end) && r.verdictFact(run) {
				p.CheckRuns = append(p.CheckRuns, run)
			}
		}
	}
	return evidence.ReadErrors
}

func orEmpty[T any](list []T) []T {
	if list == nil {
		return []T{}
	}
	return list
}

func (c *apiClient) dayPull(ctx context.Context, repo string, number int) (dayPull, error) {
	var raw struct {
		Number    int        `json:"number"`
		CreatedAt time.Time  `json:"created_at"`
		ClosedAt  *time.Time `json:"closed_at"`
		Head      struct {
			Ref  string `json:"ref"`
			SHA  string `json:"sha"`
			Repo *struct {
				FullName string `json:"full_name"`
			} `json:"repo"`
		} `json:"head"`
	}
	if err := c.get(ctx, fmt.Sprintf("/repos/%s/pulls/%d", repo, number), &raw); err != nil {
		return dayPull{}, err
	}
	if raw.Head.Repo == nil {
		return dayPull{}, fmt.Errorf("the head repository of #%d is gone, so its pushes cannot be read", number)
	}
	p := dayPull{Number: raw.Number, HeadRef: raw.Head.Ref, Head: raw.Head.SHA, CreatedAt: raw.CreatedAt, ClosedAt: raw.ClosedAt}
	if !strings.EqualFold(raw.Head.Repo.FullName, repo) {
		p.HeadRepo = raw.Head.Repo.FullName
	}
	return p, nil
}

func (c *apiClient) activitySince(ctx context.Context, repo string, since time.Time) ([]repoActivity, error) {
	var all []repoActivity
	for next := "/repos/" + repo + "/activity?per_page=100"; next != ""; {
		b, headers, err := c.request(ctx, http.MethodGet, next, nil)
		if err != nil {
			return nil, err
		}
		var page []repoActivity
		if err := json.Unmarshal(b, &page); err != nil || page == nil {
			return nil, fmt.Errorf("GitHub %s activity: invalid page", repo)
		}
		if len(page) == 0 {
			break
		}
		all = append(all, page...)
		if page[len(page)-1].Timestamp.Before(since) {
			return all, nil
		}
		next = nextPage(headers.Get("Link"))
	}
	return nil, fmt.Errorf("GitHub %s activity ends before %s", repo, since.Format(time.RFC3339))
}

func nextPage(link string) string {
	for part := range strings.SplitSeq(link, ",") {
		target, params, ok := strings.Cut(strings.TrimSpace(part), ";")
		if ok && strings.Contains(params, `rel="next"`) {
			return strings.Trim(strings.TrimSpace(target), "<>")
		}
	}
	return ""
}
