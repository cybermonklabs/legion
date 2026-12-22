package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// collectVerdictTime reads every source of the day, whatever another source's read gave, so that
// one run names every source it could not read (ReadErrors), each of which the check reads as
// UNKNOWN.
func collectVerdictTime(ctx context.Context, c *apiClient, o options, r *verdictTimeRecord) error {
	r.Repo, r.Day = o.repo, o.day
	day, _ := time.Parse(time.DateOnly, o.day)
	c.collectVerdictDispatch(ctx, r, day)
	c.collectVerdictGitHub(ctx, r, day)
	return nil
}

// readOK records err, where there is one, as a reason a source of the day is unread, and is
// whether the read succeeded.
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
	writes, err := dispatchList[labelWrite](ctx, c, "merge-window/labels", verdictDayQuery(r.Repo, day), "writes")
	var status *dispatchStatusError
	switch {
	case err == nil:
		r.LabelWrites = writes
	case errors.As(err, &status) && status.status == http.StatusNotFound:
		r.LabelsAbsent = true
		var pull struct {
			State    string     `json:"state"`
			MergedAt *time.Time `json:"merged_at"`
		}
		if err := c.get(ctx, fmt.Sprintf("/repos/%s/pulls/%d", labelWriterRepo, labelWriterPull), &pull); r.readOK(err) {
			r.LabelWriter = &labelWriter{PullRequest: labelWriterPull, State: pull.State, MergedAt: pull.MergedAt}
		}
	default:
		r.readOK(err)
	}
	if changes, err := dispatchList[designGateChange](ctx, c, "design-gate-changes", url.Values{"day": {r.Day}}, "changes"); r.readOK(err) {
		r.DesignGateChanges = changes
	}
	if changes, err := dispatchList[workflowChange](ctx, c, "workflow-changes", url.Values{"day": {r.Day}}, "changes"); r.readOK(err) {
		r.WorkflowChanges = changes
	}
	if stagings, err := dispatchList[stagingSpan](ctx, c, "merge-bot/staging", verdictDayQuery(r.Repo, day), "stagings"); r.readOK(err) {
		r.StagingsStarted = stagings
	}
	byEnd := verdictDayQuery(r.Repo, day)
	byEnd.Set("by", "ended")
	if stagings, err := dispatchList[stagingSpan](ctx, c, "merge-bot/staging", byEnd, "stagings"); r.readOK(err) {
		r.StagingsEnded = stagings
	}
	events, err := c.verdictEvents(ctx, day)
	if !r.readOK(err) {
		return
	}
	r.Events = events
	pulls := map[string]*issuePull{}
	for _, issue := range r.namedIssues() {
		if pull, err := c.issuePullOf(ctx, issue); r.readOK(err) {
			pulls[issue] = pull
		}
	}
	r.IssuePulls = pulls
}

// issuePullOf is the pull request GET /api/v1/issues/{key} names for issue, nil for none:
// GET /api/v2/issues/{key} carries none (IssueReadV2). The v1 read answers every part of the
// issue, its artifacts too, whatever its query asks, so readIssuePull reads only its start.
func (c *apiClient) issuePullOf(ctx context.Context, issue string) (*issuePull, error) {
	name := "v1/issues/" + url.PathEscape(issue)
	var pull *issuePull
	err := c.dispatchAnswer(ctx, "/api/"+name, name, url.Values{}, func(body io.Reader) error {
		var err error
		if pull, err = readIssuePull(json.NewDecoder(io.LimitReader(body, inputLimit)), issue); err != nil {
			//nolint:staticcheck // ST1005: Dispatch is the service's proper name.
			return fmt.Errorf("Dispatch %s: %w", name, err)
		}
		return nil
	})
	return pull, err
}

// readIssuePull reads an issue's v1 answer as far as its pull request. The answer writes
// pull_request, where the issue has one, before artifacts, which it always writes (api's
// issueDetail, held by TestIssueDetailWritesThePullRequestBeforeTheArtifacts). So artifacts with
// no pull_request before it means the issue has none. An answer that ends with neither cannot say
// which, and an answer of another issue is not this issue's: both are errors.
func readIssuePull(dec *json.Decoder, issue string) (*issuePull, error) {
	invalid := errors.New("invalid JSON")
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, invalid
	}
	var key string
	var pull *issuePull
	stopped := false
	for !stopped && dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, invalid
		}
		member, _ := tok.(string)
		if member == "artifacts" {
			stopped = true
			continue
		}
		target := any(&json.RawMessage{})
		switch member {
		case "key":
			target = &key
		case "pull_request":
			target = &pull
		}
		if err := dec.Decode(target); err != nil {
			return nil, invalid
		}
		stopped = member == "pull_request"
	}
	if !stopped {
		return nil, errors.New("the answer ends with no artifacts, so it cannot say whether the issue has a pull request")
	}
	if !strings.EqualFold(key, issue) {
		return nil, fmt.Errorf("the answer is of issue %q", key)
	}
	return pull, nil
}

// dispatchList is the list under key of a Dispatch answer. An answer without one is an error, so
// a changed envelope reads as unread and not as a day with nothing in it.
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

// verdictEvents reads Dispatch's event log newest first down to the day's start, and keeps the
// day's events that journal a row (journalKinds).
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
			if !within(logged.CreatedAt, day, end) || !slices.Contains(journalEventTypes, logged.Type) {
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
		if len(page) < limit || page[len(page)-1].CreatedAt.Before(day) {
			return events, nil
		}
		query.Set("before", strconv.FormatInt(page[len(page)-1].ID, 10))
	}
}

func (c *apiClient) collectVerdictGitHub(ctx context.Context, r *verdictTimeRecord, day time.Time) {
	end := day.AddDate(0, 0, 1)
	if rulesets, err := c.dayRulesets(ctx, r.Repo, day, end); r.readOK(err) {
		r.Rulesets = rulesets
	}
	if activity, err := c.activitySince(ctx, r.Repo, day); r.readOK(err) {
		r.Activity = activity
	}
	open, err := c.searchPRs(ctx, r.Repo, "is:open created:<="+r.Day)
	if !r.readOK(err) {
		return
	}
	closed, err := c.searchPRs(ctx, r.Repo, "is:closed created:<="+r.Day+" closed:>="+r.Day)
	if !r.readOK(err) {
		return
	}
	r.PullRequests = []dayPull{}
	for _, found := range append(open, closed...) {
		p, err := c.dayPull(ctx, r.Repo, found.Number)
		if !r.readOK(err) {
			continue
		}
		if p.HeadRepo != "" && r.HeadActivity[p.HeadRepo] == nil {
			if activity, err := c.activitySince(ctx, p.HeadRepo, day); r.readOK(err) {
				if r.HeadActivity == nil {
					r.HeadActivity = map[string][]repoActivity{}
				}
				r.HeadActivity[p.HeadRepo] = activity
			}
		}
		if events, err := pageList[issueEvent](ctx, c, fmt.Sprintf("/repos/%s/issues/%d/events", r.Repo, p.Number), ""); r.readOK(err) {
			p.IssueEvents = orEmpty(events)
		}
		if reviews, err := pageList[prReview](ctx, c, fmt.Sprintf("/repos/%s/pulls/%d/reviews", r.Repo, p.Number), ""); r.readOK(err) {
			p.Reviews = orEmpty(reviews)
		}
		p.CheckRuns = []verdictCheckRun{}
		var read []string
		for _, span := range p.heads(p.pushes(r.activityOf(p)), day, end) {
			if slices.Contains(read, span.sha) {
				continue
			}
			read = append(read, span.sha)
			runs, err := pageList[verdictCheckRun](ctx, c, fmt.Sprintf("/repos/%s/commits/%s/check-runs?filter=all", r.Repo, span.sha), "check_runs")
			if !r.readOK(err) {
				p.CheckRuns = nil
				break
			}
			for _, run := range runs {
				if within(run.CompletedAt, day, end) && r.requiredAt(run.CompletedAt).holds(run) {
					p.CheckRuns = append(p.CheckRuns, run)
				}
			}
		}
		r.PullRequests = append(r.PullRequests, p)
	}
}

// orEmpty is list, or an empty list where a complete read found nothing, so that a record tells
// what was read and found empty from what was not read.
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

// activitySince reads repo's activity newest first, by GitHub's cursor pages, down to an entry
// older than since: every push of the day, and the head each branch had when it began.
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

// nextPage is a Link header's rel="next" URL, empty for none.
func nextPage(link string) string {
	for part := range strings.SplitSeq(link, ",") {
		target, params, ok := strings.Cut(strings.TrimSpace(part), ";")
		if ok && strings.Contains(params, `rel="next"`) {
			return strings.Trim(strings.TrimSpace(target), "<>")
		}
	}
	return ""
}
