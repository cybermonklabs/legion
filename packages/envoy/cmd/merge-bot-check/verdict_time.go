package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

const (
	// verdictTimeLimit is the bound on the time from an event that can change a verdict to its
	// decision, at the 95th percentile.
	verdictTimeLimit = 30 * time.Second
	// verdictJoinSlack is how far a journal row's time may lie from its event's where no source_id
	// joins them: the journal times a pull request's event by the webhook's
	// pull_request.updated_at, and GitHub's issue event by its own created_at, which need not fall
	// in the same second.
	verdictJoinSlack = 2 * time.Second
	// workflowWriteLag is how long after a plan or acceptance write's own time its journal row may
	// be stamped: the handler stamps the write, and the journal's trigger stamps the row a moment
	// later, by the database's clock.
	workflowWriteLag = 2 * time.Second
	heldLabel        = "merge-window:held"
	// labelWriterAppID is the App Dispatch writes heldLabel through.
	labelWriterAppID = legionAppID
	zeroSHA          = "0000000000000000000000000000000000000000"
	attributionEvent = delivery.AttributionEventType
)

var (
	// journalIssueEvents are the issue events of a pull request that can change its verdict, each
	// under its GitHub name. A move in GitHub's merge queue is none of them, though the journal
	// records it: the merge bot, not the queue, decides what merges.
	journalIssueEvents = []string{"base_ref_changed", "closed", "reopened", "convert_to_draft", "ready_for_review",
		"labeled", "unlabeled", "review_dismissed"}
	// reviewKinds is the journal's kind of each review state it records; a review that only
	// comments writes no row.
	reviewKinds = map[string]string{"APPROVED": "approved", "CHANGES_REQUESTED": "changes_requested"}
	// branchPushTypes are the activity that moves a pull request's head branch, and mainPushTypes
	// the activity that moves main.
	branchPushTypes = []string{"push", "force_push", "branch_creation"}
	mainPushTypes   = []string{"push", "force_push", "pr_merge", "merge_queue_merge"}
	// rankFields are the fields of an issue.updated event whose change moves the issue's delivery
	// rank: its board rank, its priority, the priority it inherits and where from, and its parent.
	rankFields = []string{"rank", "priority", "resolved_priority", "priority_from", "parent"}
	// journalEventTypes are the types of Dispatch's events whose payload journalKinds reads.
	journalEventTypes = []string{"issue.updated", attributionEvent, "result.recorded", "result.retracted"}
	// windowChecks are the window's own check, under either name its writer gives it, and the
	// bot's: neither is a fact of a verdict, so the journal records no run of them.
	windowChecks = []string{mergewindow.CheckRunName, mergewindow.OrderCheckRunName, mergewindow.BotCheckRunName}
)

// verdictTimeRecord is one UTC day of Dispatch's merge-window journal, and each source of the
// events it should hold, read from that source rather than from the journal. A list that is null
// was not read.
type verdictTimeRecord struct {
	Repo string `json:"repo"`
	Day  string `json:"day"`
	// Decisions is the journal of the day before, the day and the day after, so an event near
	// midnight finds its row on whichever side its row's time fell.
	Decisions         []journalRow       `json:"decisions"`
	LabelWrites       []labelWrite       `json:"label_writes"`
	DesignGateChanges []designGateChange `json:"design_gate_changes"`
	// WorkflowChanges are the day's writes of issues' plans and acceptance runs, which append no
	// event.
	WorkflowChanges []workflowChange `json:"workflow_changes"`
	Events          []dispatchEvent  `json:"events"`
	// IssuePulls is the pull request GET /api/v1/issues/{key} names for each issue a Dispatch
	// event of the day names, null where it names none.
	IssuePulls      map[string]*issuePull `json:"issue_pulls"`
	StagingsStarted []stagingSpan         `json:"stagings_started"`
	StagingsEnded   []stagingSpan         `json:"stagings_ended"`
	Activity        []repoActivity        `json:"activity"`
	// HeadActivity is the activity of each other repository a pull request's head is in.
	HeadActivity map[string][]repoActivity `json:"head_activity,omitempty"`
	Rulesets     []dayRuleset              `json:"rulesets"`
	PullRequests []dayPull                 `json:"pull_requests"`
}

type journalRow struct {
	Number    int        `json:"number"`
	Head      string     `json:"head"`
	Kind      string     `json:"kind"`
	Source    string     `json:"source"`
	SourceID  string     `json:"source_id"`
	EventAt   time.Time  `json:"event_at"`
	DecidedAt *time.Time `json:"decided_at"`
	Verdict   string     `json:"verdict"`
	Changed   bool       `json:"changed"`
	Mergeable string     `json:"mergeable"`
	Holders   []pullHead `json:"holders"`
}

type pullHead struct {
	Number int    `json:"number"`
	Head   string `json:"head"`
}

type labelWrite struct {
	Number    int       `json:"number"`
	Head      string    `json:"head"`
	Action    string    `json:"action"`
	WrittenAt time.Time `json:"written_at"`
	Outcome   string    `json:"outcome"`
}

type designGateChange struct {
	ID        int64     `json:"id"`
	Issue     string    `json:"issue"`
	ChangedAt time.Time `json:"changed_at"`
}

type workflowChange struct {
	Node      string    `json:"node"`
	Kind      string    `json:"kind"`
	Issue     string    `json:"issue"`
	ChangedAt time.Time `json:"changed_at"`
}

// dispatchEvent is an event of Dispatch's log that can change a verdict, with the payload fields
// that say which.
type dispatchEvent struct {
	ID        int64     `json:"id"`
	IssueKey  *string   `json:"issue_key"`
	Type      string    `json:"type"`
	CreatedAt time.Time `json:"created_at"`
	Payload   struct {
		Changed []string `json:"changed,omitempty"`
		Issue   string   `json:"issue,omitempty"`
		Repo    string   `json:"repo,omitempty"`
		Number  int      `json:"number,omitempty"`
	} `json:"payload"`
}

type issuePull struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	State  string `json:"state"`
}

type stagingSpan struct {
	ID        string     `json:"id"`
	StartedAt time.Time  `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at"`
	Members   []pullHead `json:"members"`
}

type repoActivity struct {
	ID           int64     `json:"id"`
	Before       string    `json:"before"`
	After        string    `json:"after"`
	Ref          string    `json:"ref"`
	Timestamp    time.Time `json:"timestamp"`
	ActivityType string    `json:"activity_type"`
}

// verdictCheckRun is a check run at a pull request's head, with the App that posted it.
type verdictCheckRun struct {
	ID          int64     `json:"id"`
	Name        string    `json:"name"`
	Status      string    `json:"status,omitempty"`
	Conclusion  string    `json:"conclusion"`
	CompletedAt time.Time `json:"completed_at"`
	HeadSHA     string    `json:"head_sha"`
	App         struct {
		ID int64 `json:"id"`
	} `json:"app"`
}

// dayPull is a pull request open at some time of the day. HeadRepo is empty where its head is in
// the repository itself.
type dayPull struct {
	Number      int               `json:"number"`
	HeadRepo    string            `json:"head_repo,omitempty"`
	HeadRef     string            `json:"head_ref"`
	Head        string            `json:"head"`
	CreatedAt   time.Time         `json:"created_at"`
	ClosedAt    *time.Time        `json:"closed_at"`
	IssueEvents []issueEvent      `json:"issue_events"`
	Reviews     []prReview        `json:"reviews"`
	CheckRuns   []verdictCheckRun `json:"check_runs"`
}

type issueEvent struct {
	ID        int64     `json:"id"`
	Event     string    `json:"event"`
	CreatedAt time.Time `json:"created_at"`
	Label     *struct {
		Name string `json:"name"`
	} `json:"label,omitempty"`
	App *struct {
		ID int64 `json:"id"`
	} `json:"performed_via_github_app,omitempty"`
	DismissedReview *struct {
		ReviewID int64 `json:"review_id"`
	} `json:"dismissed_review,omitempty"`
}

type prReview struct {
	ID          int64     `json:"id"`
	State       string    `json:"state"`
	CommitID    string    `json:"commit_id"`
	SubmittedAt time.Time `json:"submitted_at"`
}

func collectVerdictTime(ctx context.Context, c *apiClient, o options, r *verdictTimeRecord) error {
	r.Repo, r.Day = o.repo, o.day
	day, _ := time.Parse(time.DateOnly, o.day)
	if err := c.collectVerdictDispatch(ctx, r, day); err != nil {
		return err
	}
	return c.collectVerdictGitHub(ctx, r, day)
}

func verdictDayQuery(repo string, day time.Time) url.Values {
	return url.Values{"repo": {repo}, "day": {day.Format(time.DateOnly)}}
}

func (c *apiClient) collectVerdictDispatch(ctx context.Context, r *verdictTimeRecord, day time.Time) error {
	r.Decisions = []journalRow{}
	for _, offset := range []int{-1, 0, 1} {
		rows, err := dispatchList[journalRow](ctx, c, "merge-window/decisions", verdictDayQuery(r.Repo, day.AddDate(0, 0, offset)), "events")
		if err != nil {
			return err
		}
		r.Decisions = append(r.Decisions, rows...)
	}
	var err error
	if r.LabelWrites, err = dispatchList[labelWrite](ctx, c, "merge-window/labels", verdictDayQuery(r.Repo, day), "writes"); err != nil {
		return err
	}
	if r.DesignGateChanges, err = dispatchList[designGateChange](ctx, c, "design-gate-changes", url.Values{"day": {r.Day}}, "changes"); err != nil {
		return err
	}
	if r.WorkflowChanges, err = dispatchList[workflowChange](ctx, c, "workflow-changes", url.Values{"day": {r.Day}}, "changes"); err != nil {
		return err
	}
	if r.StagingsStarted, err = dispatchList[stagingSpan](ctx, c, "merge-bot/staging", verdictDayQuery(r.Repo, day), "stagings"); err != nil {
		return err
	}
	byEnd := verdictDayQuery(r.Repo, day)
	byEnd.Set("by", "ended")
	if r.StagingsEnded, err = dispatchList[stagingSpan](ctx, c, "merge-bot/staging", byEnd, "stagings"); err != nil {
		return err
	}
	if r.Events, err = c.verdictEvents(ctx, day); err != nil {
		return err
	}
	r.IssuePulls = map[string]*issuePull{}
	for _, issue := range r.namedIssues() {
		pull, err := c.issuePullOf(ctx, issue)
		if err != nil {
			return err
		}
		r.IssuePulls[issue] = pull
	}
	return nil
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

// readIssuePull reads an issue's v1 answer as far as its pull request. The answer's members come in
// its type's order (api's issueDetail): the issue's key first, then its progress, then its pull
// request where it has one, and the long lists after it. So a member after progress that is not
// pull_request, or the answer's end, means the issue has none. An answer of another issue is an
// error, since its pull request is not this issue's.
func readIssuePull(dec *json.Decoder, issue string) (*issuePull, error) {
	invalid := errors.New("invalid JSON")
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, invalid
	}
	var key string
	var pull *issuePull
	progress := false
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, invalid
		}
		member, _ := tok.(string)
		if member == "pull_request" {
			if err := dec.Decode(&pull); err != nil {
				return nil, invalid
			}
			break
		}
		if progress {
			break
		}
		target := any(&json.RawMessage{})
		if member == "key" {
			target = &key
		}
		if err := dec.Decode(target); err != nil {
			return nil, invalid
		}
		progress = member == "progress"
	}
	if !progress && pull == nil {
		return nil, errors.New("the answer holds no progress")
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

// journalKinds are the kinds of the rows the journal writes for the event, as its trigger
// (merge_window_event_rows) writes them: none for an event of no issue.
func (e dispatchEvent) journalKinds() []string {
	if e.IssueKey == nil {
		return nil
	}
	switch e.Type {
	case "issue.updated":
		var kinds []string
		if slices.ContainsFunc(e.Payload.Changed, func(field string) bool { return slices.Contains(rankFields, field) }) {
			kinds = append(kinds, "rank")
		}
		if slices.Contains(e.Payload.Changed, "external_links") {
			kinds = append(kinds, "issue_link")
		}
		return kinds
	case attributionEvent:
		return []string{"issue_link"}
	case "result.recorded", "result.retracted":
		return []string{"result"}
	}
	return nil
}

// issues are the issues whose pull requests the event's rows name: a result's for the issue
// that recorded it and the issue whose check it is, any other's for its own issue. An
// attribution names its pull request itself.
func (e dispatchEvent) issues() []string {
	if e.IssueKey == nil || e.Type == attributionEvent {
		return nil
	}
	issues := []string{*e.IssueKey}
	if strings.HasPrefix(e.Type, "result.") && e.Payload.Issue != "" && e.Payload.Issue != *e.IssueKey {
		issues = append(issues, e.Payload.Issue)
	}
	return issues
}

// namedIssues are the issues whose pull request the day's Dispatch events need, sorted.
func (r *verdictTimeRecord) namedIssues() []string {
	var issues []string
	for _, event := range r.Events {
		if len(event.journalKinds()) > 0 {
			issues = append(issues, event.issues()...)
		}
	}
	for _, change := range r.DesignGateChanges {
		issues = append(issues, change.Issue)
	}
	for _, change := range r.WorkflowChanges {
		issues = append(issues, change.Issue)
	}
	slices.Sort(issues)
	return slices.Compact(issues)
}

func (c *apiClient) collectVerdictGitHub(ctx context.Context, r *verdictTimeRecord, day time.Time) error {
	end := day.AddDate(0, 0, 1)
	var err error
	if r.Rulesets, err = c.dayRulesets(ctx, r.Repo, day, end); err != nil {
		return err
	}
	if r.Activity, err = c.activitySince(ctx, r.Repo, day); err != nil {
		return err
	}
	open, err := c.searchPRs(ctx, r.Repo, "is:open created:<="+r.Day)
	if err != nil {
		return err
	}
	closed, err := c.searchPRs(ctx, r.Repo, "is:closed created:<="+r.Day+" closed:>="+r.Day)
	if err != nil {
		return err
	}
	r.PullRequests = []dayPull{}
	for _, found := range append(open, closed...) {
		p, err := c.dayPull(ctx, r.Repo, found.Number)
		if err != nil {
			return err
		}
		if p.HeadRepo != "" && r.HeadActivity[p.HeadRepo] == nil {
			activity, err := c.activitySince(ctx, p.HeadRepo, day)
			if err != nil {
				return err
			}
			if r.HeadActivity == nil {
				r.HeadActivity = map[string][]repoActivity{}
			}
			r.HeadActivity[p.HeadRepo] = activity
		}
		events, err := pageList[issueEvent](ctx, c, fmt.Sprintf("/repos/%s/issues/%d/events", r.Repo, p.Number), "")
		if err != nil {
			return err
		}
		p.IssueEvents = orEmpty(events)
		reviews, err := pageList[prReview](ctx, c, fmt.Sprintf("/repos/%s/pulls/%d/reviews", r.Repo, p.Number), "")
		if err != nil {
			return err
		}
		p.Reviews = orEmpty(reviews)
		p.CheckRuns = []verdictCheckRun{}
		var read []string
		for _, span := range p.heads(p.pushes(r.activityOf(p)), day, end) {
			if slices.Contains(read, span.sha) {
				continue
			}
			read = append(read, span.sha)
			runs, err := pageList[verdictCheckRun](ctx, c, fmt.Sprintf("/repos/%s/commits/%s/check-runs?filter=all", r.Repo, span.sha), "check_runs")
			if err != nil {
				return err
			}
			for _, run := range runs {
				if within(run.CompletedAt, day, end) && r.requiredAt(run.CompletedAt).holds(run) {
					p.CheckRuns = append(p.CheckRuns, run)
				}
			}
		}
		r.PullRequests = append(r.PullRequests, p)
	}
	return nil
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

// requiredSet is the checks the branch's rules require, each from its integration, or from any App
// where the rule names none.
type requiredSet []requiredCheck

func requiredChecks(rules []branchRule) requiredSet {
	var required requiredSet
	for _, rule := range rules {
		if rule.Type == "required_status_checks" {
			required = append(required, rule.Parameters.RequiredChecks...)
		}
	}
	return required
}

// holds is whether run is of a required check that is a fact of a verdict.
func (required requiredSet) holds(run verdictCheckRun) bool {
	return !slices.Contains(windowChecks, run.Name) && slices.ContainsFunc(required, func(check requiredCheck) bool {
		return check.Context == run.Name && (check.IntegrationID == nil || *check.IntegrationID == run.App.ID)
	})
}

func (r *verdictTimeRecord) activityOf(p dayPull) []repoActivity {
	if p.HeadRepo != "" {
		return r.HeadActivity[p.HeadRepo]
	}
	return r.Activity
}

// headSpan is a head a pull request held from one time until another.
type headSpan struct {
	sha         string
	from, until time.Time
}

// pushes are the activity that moved the pull request's head branch, oldest first, up to its
// close: a branch pushed after that is no longer this pull request's.
func (p dayPull) pushes(activity []repoActivity) []repoActivity {
	var pushes []repoActivity
	ref := "refs/heads/" + p.HeadRef
	for _, entry := range activity {
		if entry.Ref == ref && slices.Contains(branchPushTypes, entry.ActivityType) && entry.After != zeroSHA &&
			(p.ClosedAt == nil || !entry.Timestamp.After(*p.ClosedAt)) {
			pushes = append(pushes, entry)
		}
	}
	slices.SortFunc(pushes, func(a, b repoActivity) int {
		return cmp.Or(a.Timestamp.Compare(b.Timestamp), cmp.Compare(a.ID, b.ID))
	})
	return pushes
}

// within is whether t falls in [from, until).
func within(t, from, until time.Time) bool {
	return !t.Before(from) && t.Before(until)
}

// headAt is the head the pull request held at t: the last push at or before t, else what the
// first push after t replaced, else its head now.
func (p dayPull) headAt(pushes []repoActivity, t time.Time) string {
	for i, push := range pushes {
		if push.Timestamp.After(t) {
			if i > 0 {
				return pushes[i-1].After
			}
			if push.Before != zeroSHA {
				return push.Before
			}
			return p.Head
		}
	}
	if len(pushes) > 0 {
		return pushes[len(pushes)-1].After
	}
	return p.Head
}

func (p dayPull) open(t time.Time) bool {
	return !t.Before(p.CreatedAt) && (p.ClosedAt == nil || t.Before(*p.ClosedAt))
}

// heads are the heads the pull request held while open in [day, end).
func (p dayPull) heads(pushes []repoActivity, day, end time.Time) []headSpan {
	from, until := day, end
	if p.CreatedAt.After(from) {
		from = p.CreatedAt
	}
	if p.ClosedAt != nil && p.ClosedAt.Before(until) {
		until = *p.ClosedAt
	}
	if !from.Before(until) {
		return nil
	}
	spans := []headSpan{{sha: p.headAt(pushes, from), from: from}}
	for _, push := range pushes {
		if push.Timestamp.After(from) && push.Timestamp.Before(until) {
			spans[len(spans)-1].until = push.Timestamp
			spans = append(spans, headSpan{sha: push.After, from: push.Timestamp})
		}
	}
	spans[len(spans)-1].until = until
	return spans
}

// sourceEvent is an event read from its own source, with that source's time.
type sourceEvent struct {
	source, kind, sourceID, head string
	number                       int
	at                           time.Time
	// lag is how long after at the journal's own clock may stamp the event's row, for a source
	// whose time is stamped before the write that the journal's trigger sees.
	lag time.Duration
}

func (e sourceEvent) String() string {
	return fmt.Sprintf("%s %s of #%d at %s (%s)", e.source, e.kind, e.number, e.head, e.at.Format(time.RFC3339Nano))
}

func checkVerdictTime(r *verdictTimeRecord, _ options) result {
	var out result
	day, err := time.Parse(time.DateOnly, r.Day)
	if err != nil {
		out.unread("verdict-time day %q is unreadable", r.Day)
		return out
	}
	end := day.AddDate(0, 0, 1)
	for _, source := range r.unread() {
		out.unread("%s unread", source)
	}
	for _, fault := range r.rulesetFaults(day) {
		out.unread("%s", fault)
	}
	if len(out.unknown) > 0 {
		return out
	}
	pulls := map[int]*dayPull{}
	pushes := map[int][]repoActivity{}
	for i := range r.PullRequests {
		p := &r.PullRequests[i]
		pulls[p.Number], pushes[p.Number] = p, p.pushes(r.activityOf(*p))
	}
	events := append(r.githubEvents(day, end, pushes), r.dispatchEvents(day, end, pulls, pushes)...)
	if len(events) == 0 {
		out.unread("no event on %s", r.Day)
	}
	if len(out.unknown) > 0 {
		return out
	}
	slices.SortStableFunc(events, func(a, b sourceEvent) int { return a.at.Compare(b.at) })
	used := make([]bool, len(r.Decisions))
	counts := map[string]int{}
	var times []time.Duration
	var largest time.Duration
	var slowest sourceEvent
	for _, event := range events {
		counts[event.source]++
		i := joinRow(event, r.Decisions, used)
		if i < 0 {
			out.fail("no journal row for %s", event)
			continue
		}
		used[i] = true
		row := r.Decisions[i]
		if event.source == "dispatch" && !timedByDispatch(event, row.EventAt) {
			out.fail("%s", clockFault(event, row, events))
		}
		if row.DecidedAt == nil {
			out.fail("no decision for %s", event)
			continue
		}
		took := row.DecidedAt.Sub(event.at)
		if len(times) == 0 || took > largest {
			largest, slowest = took, event
		}
		times = append(times, took)
	}
	out.summary = append(out.summary, fmt.Sprintf("events on %s: %d from GitHub, %d from Dispatch", r.Day, counts["github"], counts["dispatch"]))
	if len(times) > 0 {
		slices.Sort(times)
		p95 := nearestRank(times, 0.95)
		out.summary = append(out.summary, fmt.Sprintf("decision time of %d decided events: 50th percentile %s, 95th percentile %s, largest %s (%s)",
			len(times), nearestRank(times, 0.50), p95, largest, slowest))
		if overLimit(p95) {
			out.fail("95th percentile decision time %s exceeds %s", p95, verdictTimeLimit)
		}
	}
	if len(r.LabelWrites) == 0 {
		out.summary = append(out.summary, "the CI gate wrote no label that day, so no label write is required")
		return out
	}
	r.checkLabelWrites(day, end, pulls, &out)
	return out
}

// unread names each source the record holds no reading of.
func (r *verdictTimeRecord) unread() []string {
	var unread []string
	for _, source := range []struct {
		name string
		read bool
	}{
		{"decision journal", r.Decisions != nil}, {"label writes", r.LabelWrites != nil},
		{"design-gate changes", r.DesignGateChanges != nil}, {"workflow changes", r.WorkflowChanges != nil}, {"event log", r.Events != nil},
		{"issue pull requests", r.IssuePulls != nil}, {"stagings by start day", r.StagingsStarted != nil},
		{"stagings by end day", r.StagingsEnded != nil}, {"repository activity", r.Activity != nil},
		{"rulesets", r.Rulesets != nil}, {"pull requests", r.PullRequests != nil},
	} {
		if !source.read {
			unread = append(unread, source.name)
		}
	}
	for _, p := range r.PullRequests {
		for _, source := range []struct {
			name string
			read bool
		}{
			{"issue events", p.IssueEvents != nil}, {"reviews", p.Reviews != nil}, {"check runs", p.CheckRuns != nil},
			{"head repository activity", p.HeadRepo == "" || r.HeadActivity[p.HeadRepo] != nil},
		} {
			if !source.read {
				unread = append(unread, fmt.Sprintf("%s of #%d", source.name, p.Number))
			}
		}
	}
	for _, issue := range r.namedIssues() {
		if _, read := r.IssuePulls[issue]; !read {
			unread = append(unread, "the pull request of "+issue)
		}
	}
	return unread
}

// overLimit is whether a day's 95th percentile decision time is over the bound: the bound itself
// passes.
func overLimit(p95 time.Duration) bool {
	return p95 > verdictTimeLimit
}

// timedByDispatch is whether a Dispatch row's time rowAt is its source's own. The trigger copies
// the event's created_at, the change's changed_at, or the staging's started_at or ended_at; a
// workflow write's row takes the trigger's clock, a moment after the handler stamped the write, so
// it may lie up to event.lag after its source. A row timed otherwise took its time from another
// clock.
func timedByDispatch(event sourceEvent, rowAt time.Time) bool {
	lag := rowAt.Sub(event.at)
	return lag >= 0 && lag <= event.lag
}

// githubEvents are the day's events GitHub records: each push to main and to an open pull
// request's head, a pull request's opening as the push of its first head, its issue events, its
// approvals and reviews that request changes, and each run of a required check that completed at
// the head it then held.
func (r *verdictTimeRecord) githubEvents(day, end time.Time, pushes map[int][]repoActivity) []sourceEvent {
	inDay := func(t time.Time) bool { return within(t, day, end) }
	var events []sourceEvent
	for _, entry := range r.Activity {
		if entry.Ref == "refs/heads/main" && slices.Contains(mainPushTypes, entry.ActivityType) && inDay(entry.Timestamp) {
			events = append(events, sourceEvent{source: "github", kind: "main_push", sourceID: entry.After, head: entry.After, at: entry.Timestamp})
		}
	}
	for _, p := range r.PullRequests {
		branch := pushes[p.Number]
		push := func(head string, at time.Time) sourceEvent {
			return sourceEvent{source: "github", kind: "push", sourceID: head, head: head, number: p.Number, at: at}
		}
		// A head pushed before the pull request opened is no event until it opens.
		if inDay(p.CreatedAt) {
			events = append(events, push(p.headAt(branch, p.CreatedAt), p.CreatedAt))
		}
		for _, entry := range branch {
			if entry.Timestamp.After(p.CreatedAt) && p.open(entry.Timestamp) && inDay(entry.Timestamp) {
				events = append(events, push(entry.After, entry.Timestamp))
			}
		}
		for _, e := range p.IssueEvents {
			if !slices.Contains(journalIssueEvents, e.Event) || !inDay(e.CreatedAt) {
				continue
			}
			event := sourceEvent{source: "github", kind: e.Event, head: p.headAt(branch, e.CreatedAt), number: p.Number, at: e.CreatedAt}
			if e.DismissedReview != nil {
				event.sourceID = strconv.FormatInt(e.DismissedReview.ReviewID, 10)
			}
			events = append(events, event)
		}
		for _, review := range p.Reviews {
			kind, ok := reviewKinds[strings.ToUpper(review.State)]
			if ok && inDay(review.SubmittedAt) {
				events = append(events, sourceEvent{source: "github", kind: kind, sourceID: strconv.FormatInt(review.ID, 10), head: review.CommitID, number: p.Number, at: review.SubmittedAt})
			}
		}
		for _, span := range p.heads(branch, day, end) {
			for _, run := range p.CheckRuns {
				if run.HeadSHA == span.sha && run.Status == "completed" && within(run.CompletedAt, span.from, span.until) && r.requiredAt(run.CompletedAt).holds(run) {
					events = append(events, sourceEvent{source: "github", kind: "check_run", sourceID: strconv.FormatInt(run.ID, 10), head: span.sha, number: p.Number, at: run.CompletedAt})
				}
			}
		}
	}
	return events
}

// dispatchEvents are the day's changes Dispatch records, each for every open pull request it
// names, as the journal's triggers write them: a change of rank, issue link or result from the
// event log, a result from a write of an issue's plan or acceptance run, a design-gate change, and
// a bot group's start and end for each member.
func (r *verdictTimeRecord) dispatchEvents(day, end time.Time, pulls map[int]*dayPull, pushes map[int][]repoActivity) []sourceEvent {
	inDay := func(t time.Time) bool { return within(t, day, end) }
	var events []sourceEvent
	on := func(kind, id string, numbers []int, at time.Time, lag time.Duration) {
		slices.Sort(numbers)
		for _, number := range slices.Compact(numbers) {
			if p := pulls[number]; p != nil && p.open(at) {
				events = append(events, sourceEvent{source: "dispatch", kind: kind, sourceID: id, head: p.headAt(pushes[number], at), number: number, at: at, lag: lag})
			}
		}
	}
	pullsOf := func(issues ...string) []int {
		var numbers []int
		for _, issue := range issues {
			if pull := r.IssuePulls[issue]; pull != nil && strings.EqualFold(pull.Repo, r.Repo) {
				numbers = append(numbers, pull.Number)
			}
		}
		return numbers
	}
	for _, e := range r.Events {
		kinds := e.journalKinds()
		if len(kinds) == 0 || !inDay(e.CreatedAt) {
			continue
		}
		numbers := pullsOf(e.issues()...)
		if e.Type == attributionEvent && strings.EqualFold(e.Payload.Repo, r.Repo) {
			numbers = []int{e.Payload.Number}
		}
		for _, kind := range kinds {
			on(kind, strconv.FormatInt(e.ID, 10), numbers, e.CreatedAt, 0)
		}
	}
	for _, change := range r.DesignGateChanges {
		if inDay(change.ChangedAt) {
			on("design_gate", strconv.FormatInt(change.ID, 10), pullsOf(change.Issue), change.ChangedAt, 0)
		}
	}
	for _, change := range r.WorkflowChanges {
		if inDay(change.ChangedAt) {
			on("result", change.Node, pullsOf(change.Issue), change.ChangedAt, workflowWriteLag)
		}
	}
	group := func(kind string, staging stagingSpan, at time.Time) {
		for _, member := range staging.Members {
			events = append(events, sourceEvent{source: "dispatch", kind: kind, sourceID: staging.ID, head: member.Head, number: member.Number, at: at})
		}
	}
	for _, staging := range r.StagingsStarted {
		if inDay(staging.StartedAt) {
			group("group_started", staging, staging.StartedAt)
		}
	}
	for _, staging := range r.StagingsEnded {
		if staging.EndedAt != nil && inDay(*staging.EndedAt) {
			group("group_ended", staging, *staging.EndedAt)
		}
	}
	return events
}

// joinRow is the unused journal row of event: the one with its source_id where both carry one,
// else the nearest in time within verdictJoinSlack at its head. -1 for none.
func joinRow(event sourceEvent, rows []journalRow, used []bool) int {
	best, gap := -1, time.Duration(0)
	for i, row := range rows {
		if used[i] || row.Source != event.source || row.Kind != event.kind || row.Number != event.number {
			continue
		}
		if event.sourceID != "" && row.SourceID != "" {
			if row.SourceID == event.sourceID {
				return i
			}
			continue
		}
		if d := row.EventAt.Sub(event.at).Abs(); row.Head == event.head && d <= verdictJoinSlack && (best < 0 || d < gap) {
			best, gap = i, d
		}
	}
	return best
}

func clockFault(event sourceEvent, row journalRow, events []sourceEvent) string {
	fault := fmt.Sprintf("dispatch %s row of #%d (source %s) is timed %s, not by Dispatch's %s", event.kind, event.number, event.sourceID,
		row.EventAt.Format(time.RFC3339Nano), event.at.Format(time.RFC3339Nano))
	for _, other := range events {
		if other.source == "github" && other.number == event.number && other.at.Equal(row.EventAt) {
			return fault + ", the GitHub time of " + other.String()
		}
	}
	return fault
}

// nearestRank is the ceil(q*n)th of sorted, so each figure printed is one event's time.
func nearestRank(sorted []time.Duration, q float64) time.Duration {
	return sorted[max(int(math.Ceil(q*float64(len(sorted))))-1, 0)]
}

// checkLabelWrites fails each changed decision of the day whose verdict the held label does not
// match in the pull request's GitHub timeline when it is decided, and that no write of Dispatch's
// App brings to match after it. A decision of no verdict (a closed or draft pull request) asks for
// no label.
func (r *verdictTimeRecord) checkLabelWrites(day, end time.Time, pulls map[int]*dayPull, out *result) {
	type pass struct {
		number int
		at     time.Time
	}
	checked := map[pass]bool{}
	for _, row := range r.Decisions {
		if row.DecidedAt == nil || !row.Changed || row.Verdict == "" || row.Number == 0 || !within(row.EventAt, day, end) {
			continue
		}
		decided := pass{row.Number, *row.DecidedAt}
		if checked[decided] {
			continue
		}
		checked[decided] = true
		p := pulls[row.Number]
		if p == nil {
			out.unread("#%d has a changed decision at %s but is not among the day's pull requests", row.Number, decided.at.Format(time.RFC3339Nano))
			continue
		}
		held := row.Verdict == "held"
		if p.labeledAt(decided.at) == held {
			continue
		}
		write := "unlabeled"
		if held {
			write = "labeled"
		}
		if !p.labelWriteFollows(write, decided.at) {
			out.fail("#%d changed to %s at %s, and no %s %s by App %d follows it in its timeline",
				row.Number, row.Verdict, decided.at.Format(time.RFC3339Nano), heldLabel, write, labelWriterAppID)
		}
	}
	out.summary = append(out.summary, fmt.Sprintf("the CI gate wrote %d labels that day; %d changed decisions were held to its label", len(r.LabelWrites), len(checked)))
}

// labeledAt is whether the pull request carried heldLabel just before at, by its timeline.
func (p dayPull) labeledAt(at time.Time) bool {
	labeled, last := false, time.Time{}
	for _, e := range p.IssueEvents {
		if e.Label != nil && e.Label.Name == heldLabel && (e.Event == "labeled" || e.Event == "unlabeled") &&
			e.CreatedAt.Before(at) && !e.CreatedAt.Before(last) {
			labeled, last = e.Event == "labeled", e.CreatedAt
		}
	}
	return labeled
}

// labelWriteFollows is whether the pull request's timeline holds a write of heldLabel of kind write
// (labeled or unlabeled) by Dispatch's App at or after decided. GitHub times an issue event to the
// second, so a write in the second of the decision counts as after it.
func (p dayPull) labelWriteFollows(write string, decided time.Time) bool {
	return slices.ContainsFunc(p.IssueEvents, func(e issueEvent) bool {
		return e.Event == write && e.Label != nil && e.Label.Name == heldLabel && e.App != nil && e.App.ID == labelWriterAppID &&
			!e.CreatedAt.Before(decided.Truncate(time.Second))
	})
}
