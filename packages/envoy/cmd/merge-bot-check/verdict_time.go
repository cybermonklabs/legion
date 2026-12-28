package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

func verdictTimeCommand() subcommand {
	command := newSubcommand("verdict-time", "Checks that Dispatch decides each event that can change a verdict within 30s at the 95th percentile: every event, read from its own source, has a decided row in the merge window's journal; a Dispatch row carries Dispatch's time, not GitHub's; while the CI gate writes labels, each changed verdict that the held label does not match gets Dispatch's label write.\nEvidence: an independent source manifest for the full UTC day; the journal (GET /api/v2/merge-window/decisions) and the day's label writes; GitHub's repository activity, each pull request's issue events, reviews, and the runs at its heads of the checks main's rulesets required then; Dispatch's event log, plan and acceptance writes, design-gate changes, stagings by start and by end day, and all pull requests credited to the issues named by those sources.",
		collectVerdictTime, checkVerdictTime)
	command.flags = func(fs *flag.FlagSet, o *options) {
		fs.StringVar(&o.sourceManifest, "source-manifest", "", "JSON file with repo, day and every independently captured source event for that UTC day; required for a live verdict")
		fs.StringVar(&o.day, "day", "", "UTC date, YYYY-MM-DD")
	}
	command.liveArgs = func(o *options, _ *flag.FlagSet) error {
		if _, err := time.Parse(time.DateOnly, o.day); err != nil {
			return errors.New("--day must be YYYY-MM-DD")
		}
		return nil
	}
	return command
}

const (
	verdictTimeLimit = 30 * time.Second
	verdictJoinSlack = 2 * time.Second
	workflowWriteLag = 2 * time.Second
	heldLabel        = "merge-window:held"
	labelWriterAppID = legionAppID
	zeroSHA          = "0000000000000000000000000000000000000000"
	attributionEvent = delivery.AttributionEventType
)

var (
	journalIssueEvents = []string{"base_ref_changed", "closed", "reopened", "convert_to_draft", "ready_for_review",
		"labeled", "unlabeled", "review_dismissed"}
	reviewKinds       = map[string]string{"APPROVED": "approved", "CHANGES_REQUESTED": "changes_requested"}
	branchPushTypes   = []string{"push", "force_push", "branch_creation"}
	mainPushTypes     = []string{"push", "force_push", "pr_merge", "merge_queue_merge"}
	rankFields        = []string{"rank", "priority", "resolved_priority", "priority_from", "parent"}
	journalEventTypes = []string{"issue.updated", attributionEvent, "result.recorded", "result.retracted"}
)

type verdictTimeRecord struct {
	Repo              string                    `json:"repo"`
	Day               string                    `json:"day"`
	Decisions         []journalRow              `json:"decisions"`
	LabelWrites       []labelWrite              `json:"label_writes"`
	LabelsAbsent      bool                      `json:"labels_absent,omitempty"`
	LabelWriter       *labelWriter              `json:"label_writer,omitempty"`
	ReadErrors        []string                  `json:"read_errors,omitempty"`
	DesignGateChanges []designGateChange        `json:"design_gate_changes"`
	WorkflowChanges   []workflowChange          `json:"workflow_changes"`
	Events            []dispatchEvent           `json:"events"`
	IssueAssociations map[string][]issuePull    `json:"issue_associations"`
	SourceManifest    []verdictManifestEvent    `json:"source_manifest"`
	IssuePulls        map[string]*issuePull     `json:"issue_pulls"`
	StagingsStarted   []stagingSpan             `json:"stagings_started"`
	StagingsEnded     []stagingSpan             `json:"stagings_ended"`
	Activity          []repoActivity            `json:"activity"`
	HeadActivity      map[string][]repoActivity `json:"head_activity,omitempty"`
	Rulesets          []dayRuleset              `json:"rulesets"`
	PullRequests      []dayPull                 `json:"pull_requests"`
}

type journalRow struct {
	Number        int        `json:"number"`
	Head          string     `json:"head"`
	Kind          string     `json:"kind"`
	Source        string     `json:"source"`
	SourceID      string     `json:"source_id"`
	EventAt       time.Time  `json:"event_at"`
	DecidedAt     *time.Time `json:"decided_at"`
	Verdict       string     `json:"verdict"`
	Changed       bool       `json:"changed"`
	Mergeable     string     `json:"mergeable"`
	Holders       []pullHead `json:"holders"`
	PeerReadUntil *time.Time `json:"peer_read_until,omitempty"`
}

func (row journalRow) inPeerGap() bool {
	return row.Verdict == "unread" && row.PeerReadUntil != nil && row.DecidedAt != nil && row.DecidedAt.Before(*row.PeerReadUntil)
}

func closes(row, next journalRow) (text string, sure bool) {
	switch {
	case next.inPeerGap() || (next.Verdict == "held") != (row.Verdict == "held"):
		return fmt.Sprintf(" before its %s decision at %s", next.Verdict, next.DecidedAt.Format(time.RFC3339Nano)), true
	case row.Head == "" || next.Head == "":
		return fmt.Sprintf(" before its %s decision at %s, whose head is not read", next.Verdict, next.DecidedAt.Format(time.RFC3339Nano)), false
	case next.Head != row.Head:
		return fmt.Sprintf(" before its %s decision at %s on another head, %s", next.Verdict, next.DecidedAt.Format(time.RFC3339Nano), next.Head), true
	}
	return "", false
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

const (
	labelWriterRepo = "cybermonklabs/legion"
	labelWriterPull = 11123
)

type labelWriter struct {
	PullRequest int        `json:"pull_request"`
	State       string     `json:"state"`
	MergedAt    *time.Time `json:"merged_at"`
}

func (r *verdictTimeRecord) labelReading(end time.Time) (judge bool, unknown, note string) {
	w := r.LabelWriter
	switch {
	case r.LabelWrites != nil:
		return true, "", ""
	case !r.LabelsAbsent:
		return false, "label writes unread", ""
	case w == nil:
		return false, "the labels route answered 404, and the label writer's pull request is unread", ""
	case w.MergedAt != nil && w.MergedAt.Before(end):
		return false, fmt.Sprintf("the labels route answered 404, though the label writer, #%d, merged at %s, before the day ended",
			w.PullRequest, w.MergedAt.Format(time.RFC3339)), ""
	case w.MergedAt == nil && w.State != "open":
		return false, fmt.Sprintf("the labels route answered 404, and the label writer's pull request, #%d, is %s unmerged, so which pull request writes labels is not known",
			w.PullRequest, w.State), ""
	}
	return false, "", fmt.Sprintf("the labels route answered 404, and the label writer, #%d, had not merged when the day ended, so no label write is judged", w.PullRequest)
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

type dispatchEvent struct {
	ID        int64     `json:"id"`
	IssueKey  *string   `json:"issue_key"`
	Type      string    `json:"type"`
	CreatedAt time.Time `json:"created_at"`
	Payload   struct {
		Changed []string        `json:"changed,omitempty"`
		Issue   string          `json:"issue,omitempty"`
		Repo    string          `json:"repo,omitempty"`
		Number  int             `json:"number,omitempty"`
		From    json.RawMessage `json:"from,omitempty"`
		To      json.RawMessage `json:"to,omitempty"`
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

func (r *verdictTimeRecord) activityOf(p dayPull) []repoActivity {
	if p.HeadRepo != "" {
		return r.HeadActivity[p.HeadRepo]
	}
	return r.Activity
}

type headSpan struct {
	sha         string
	from, until time.Time
}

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

func within(t, from, until time.Time) bool {
	return !t.Before(from) && t.Before(until)
}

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

type sourceEvent struct {
	source, kind, sourceID, head string
	number                       int
	at                           time.Time
	lag                          time.Duration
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
	for _, reason := range r.ReadErrors {
		out.unread("%s", reason)
	}
	for _, source := range r.unread() {
		out.unread("%s unread", source)
	}
	judgeLabels, labelsUnknown, labelsNote := r.labelReading(end)
	if labelsUnknown != "" {
		out.unread("%s", labelsUnknown)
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
	dispatch, err := r.dispatchEvents(day, end, pulls, pushes)
	if err != nil {
		out.unread("%v", err)
		return out
	}
	events := append(r.githubEvents(day, end, pushes), dispatch...)
	r.checkManifest(events, day, end, &out)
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
	if !judgeLabels {
		out.summary = append(out.summary, labelsNote)
		return out
	}
	r.checkLabelWrites(day, end, pulls, pushes, &out)
	return out
}

func (r *verdictTimeRecord) unread() []string {
	var unread []string
	for _, source := range []struct {
		name string
		read bool
	}{
		{"decision journal", r.Decisions != nil},
		{"design-gate changes", r.DesignGateChanges != nil}, {"workflow changes", r.WorkflowChanges != nil}, {"event log", r.Events != nil},
		{"issue pull requests", r.IssueAssociations != nil || r.IssuePulls != nil}, {"stagings by start day", r.StagingsStarted != nil},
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
		var read bool
		if r.IssueAssociations == nil {
			_, read = r.IssuePulls[issue]
		} else {
			read = r.IssueAssociations[issue] != nil
		}
		if !read {
			unread = append(unread, "the pull requests of "+issue)
		}
	}
	return unread
}

func overLimit(p95 time.Duration) bool {
	return p95 > verdictTimeLimit
}

func timedByDispatch(event sourceEvent, rowAt time.Time) bool {
	lag := rowAt.Sub(event.at)
	return lag >= 0 && lag <= event.lag
}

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
			events = append(events, p.issueSource(branch, e))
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

func (p dayPull) issueSource(branch []repoActivity, e issueEvent) sourceEvent {
	event := sourceEvent{source: "github", kind: e.Event, head: p.headAt(branch, e.CreatedAt), number: p.Number, at: e.CreatedAt}
	if e.DismissedReview != nil {
		event.sourceID = strconv.FormatInt(e.DismissedReview.ReviewID, 10)
	}
	return event
}

func (r *verdictTimeRecord) dispatchEvents(day, end time.Time, pulls map[int]*dayPull, pushes map[int][]repoActivity) ([]sourceEvent, error) {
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
	moves := r.associationMoves()
	pullsOf := func(at time.Time, issues ...string) ([]int, error) {
		numbers, read := r.issuesAt(moves, at, issues)
		if !read {
			return nil, fmt.Errorf("issue associations for %v at %s are unread", issues, at.Format(time.RFC3339Nano))
		}
		return numbers, nil
	}
	for _, e := range r.Events {
		kinds := e.journalKinds()
		if len(kinds) == 0 || !inDay(e.CreatedAt) {
			continue
		}
		numbers, err := pullsOf(e.CreatedAt, e.issues()...)
		if err != nil {
			return nil, err
		}
		if e.Type == attributionEvent && strings.EqualFold(e.Payload.Repo, r.Repo) {
			numbers = []int{e.Payload.Number}
		}
		for _, kind := range kinds {
			on(kind, strconv.FormatInt(e.ID, 10), numbers, e.CreatedAt, 0)
		}
	}
	for _, change := range r.DesignGateChanges {
		if inDay(change.ChangedAt) {
			numbers, err := pullsOf(change.ChangedAt, change.Issue)
			if err != nil {
				return nil, err
			}
			on("design_gate", strconv.FormatInt(change.ID, 10), numbers, change.ChangedAt, 0)
		}
	}
	for _, change := range r.WorkflowChanges {
		if inDay(change.ChangedAt) {
			numbers, err := pullsOf(change.ChangedAt, change.Issue)
			if err != nil {
				return nil, err
			}
			on("result", change.Node, numbers, change.ChangedAt, workflowWriteLag)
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
	return events, nil
}

func joinRow(event sourceEvent, rows []journalRow, used []bool) int {
	best, gap := -1, time.Duration(0)
	for i, row := range rows {
		d, ok := joinGap(event, row)
		switch {
		case used[i] || !ok:
		case event.sourceID != "" && row.SourceID != "":
			return i
		case best < 0 || d < gap:
			best, gap = i, d
		}
	}
	return best
}

func joinGap(event sourceEvent, row journalRow) (time.Duration, bool) {
	if row.Source != event.source || row.Kind != event.kind || row.Number != event.number {
		return 0, false
	}
	if event.sourceID != "" && row.SourceID != "" {
		return 0, row.SourceID == event.sourceID
	}
	d := row.EventAt.Sub(event.at).Abs()
	return d, row.Head == event.head && d <= verdictJoinSlack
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

func nearestRank(sorted []time.Duration, q float64) time.Duration {
	return sorted[max(int(math.Ceil(q*float64(len(sorted))))-1, 0)]
}

func (r *verdictTimeRecord) readDecisions(day, end time.Time) (read []journalRow, own map[int][]journalRow) {
	own = map[int][]journalRow{}
	for _, row := range r.Decisions {
		if row.DecidedAt == nil || row.Number == 0 || !within(row.EventAt, day.AddDate(0, 0, -1), end.AddDate(0, 0, 1)) {
			continue
		}
		read = append(read, row)
		if row.Source == "github" && (row.Kind == "labeled" || row.Kind == "unlabeled") {
			own[row.Number] = append(own[row.Number], row)
		}
	}
	return read, own
}

func (r *verdictTimeRecord) checkLabelWrites(day, end time.Time, pulls map[int]*dayPull, pushes map[int][]repoActivity, out *result) {
	type pass struct {
		number int
		at     time.Time
	}
	read := end.AddDate(0, 0, 1)
	journal, own := r.readDecisions(day, end)
	var due, gaps, other []journalRow
	decisions := map[int][]time.Time{}
	for _, row := range journal {
		decisions[row.Number] = append(decisions[row.Number], *row.DecidedAt)
		switch {
		case row.Verdict == "":
		case !within(row.EventAt, day, end):
			other = append(other, row)
		case row.inPeerGap():
			gaps = append(gaps, row)
		default:
			due = append(due, row)
		}
	}
	byDecision := func(a, b journalRow) int { return a.DecidedAt.Compare(*b.DecidedAt) }
	slices.SortStableFunc(due, byDecision)
	slices.SortStableFunc(gaps, byDecision)
	ordered := map[int][]journalRow{}
	for _, row := range slices.Concat(due, gaps, other) {
		ordered[row.Number] = append(ordered[row.Number], row)
	}
	for _, rows := range ordered {
		slices.SortStableFunc(rows, byDecision)
	}
	seen, checked := map[pass]bool{}, map[pass]bool{}
	labels := map[int][]placedLabel{}
	placed := func(number int) []placedLabel {
		if _, ok := labels[number]; !ok {
			labels[number] = r.placedLabels(pulls[number], pushes[number], own[number])
		}
		return labels[number]
	}
	places := map[pass]heldAt{}
	placeOf := func(number int, t time.Time) heldAt {
		key := pass{number, t}
		if _, ok := places[key]; !ok {
			places[key] = placeAt(placed(number), t)
		}
		return places[key]
	}
	for _, row := range due {
		decided := pass{row.Number, *row.DecidedAt}
		if seen[decided] {
			continue
		}
		seen[decided] = true
		if row.Changed {
			checked[decided] = true
		}
		if pulls[row.Number] == nil {
			out.unread("#%d has a decision at %s but is not among the day's pull requests", row.Number, decided.at.Format(time.RFC3339Nano))
			continue
		}
		held := row.Verdict == "held"
		at := placeOf(row.Number, decided.at)
		_, known, unnamed := at.labeled()
		if !known && unnamed >= 0 {
			l := at.labels[unnamed]
			out.unread("#%d's %s decision at %s cannot read %s: GitHub lists its %s event at %s with no label name",
				row.Number, row.Verdict, decided.at.Format(time.RFC3339Nano), heldLabel, l.event(), l.second.Format(time.RFC3339))
			continue
		}
		stop := heldAt{labels: at.labels, lo: len(at.labels), hi: len(at.labels)}
		soon, closed, early, soonAt := stop, "", "", time.Time{}
		rows := ordered[row.Number]
		from, _ := slices.BinarySearchFunc(rows, decided.at, func(r journalRow, t time.Time) int { return r.DecidedAt.Compare(t) })
		for _, next := range rows[from:] {
			if !next.DecidedAt.After(decided.at) {
				continue
			}
			text, sure := closes(row, next)
			if text == "" {
				continue
			}
			h := placeOf(row.Number, *next.DecidedAt)
			if early == "" {
				soon, early, soonAt = h, text, *next.DecidedAt
			}
			if sure {
				stop, closed = h, text
				break
			}
		}
		if early == "" || soonAt.After(read) {
			soon, early = placeOf(row.Number, read), fmt.Sprintf(" before the decisions from %s on, which it does not read", read.Format(time.RFC3339Nano))
		}
		write := "unlabeled"
		if held {
			write = "labeled"
		}
		met, missed, unsure := at.answered(soon, stop, held)
		switch {
		case met && !missed:
		case missed && !met && row.Changed:
			out.fail("#%d changed to %s at %s, and no %s %s by App %d follows it in its timeline%s",
				row.Number, row.Verdict, decided.at.Format(time.RFC3339Nano), heldLabel, write, labelWriterAppID, closed)
		case missed && !met:
			out.fail("#%d stayed %s at %s while %s did not match it, and no %s %s by App %d follows it in its timeline%s",
				row.Number, row.Verdict, decided.at.Format(time.RFC3339Nano), heldLabel, heldLabel, write, labelWriterAppID, closed)
		case !known || unsure < 0:
			out.unread("#%d's %s decision at %s cannot be ordered against the %s events GitHub lists in its second",
				row.Number, row.Verdict, decided.at.Format(time.RFC3339Nano), heldLabel)
		case unsure < at.hi || at.labels[unsure].unnamed:
			out.unread("#%d's %s decision at %s cannot be ordered against App %d's %s",
				row.Number, row.Verdict, decided.at.Format(time.RFC3339Nano), labelWriterAppID, at.labels[unsure].what())
		default:
			out.unread("#%d's %s decision at %s cannot tell whether App %d's %s came%s",
				row.Number, row.Verdict, decided.at.Format(time.RFC3339Nano), labelWriterAppID, at.labels[unsure].what(), early)
		}
	}
	for _, row := range gaps {
		decided := pass{row.Number, *row.DecidedAt}
		if seen[decided] {
			continue
		}
		seen[decided] = true
		if pulls[row.Number] == nil {
			out.unread("#%d has a decision at %s but is not among the day's pull requests", row.Number, decided.at.Format(time.RFC3339Nano))
			continue
		}
		next := *row.PeerReadUntil
		for _, at := range decisions[row.Number] {
			if at.After(decided.at) && at.Before(next) {
				next = at
			}
		}
		events := placed(row.Number)
		start, stop := placeAt(events, decided.at), placeAt(events, next)
		unsure, failed := -1, false
		for w, l := range events {
			from, to := start.side(w), stop.side(w)
			if !l.app || from < 0 || to > 0 {
				continue
			}
			if from == 0 || to == 0 || l.unnamed {
				if unsure < 0 {
					unsure = w
				}
				continue
			}
			out.fail("#%d read unread at %s in a gap in another pull request's facts, before its peer_read_until %s, and App %d's %s %s at %s came before its next decision: the gap keeps the label",
				row.Number, decided.at.Format(time.RFC3339Nano), row.PeerReadUntil.Format(time.RFC3339Nano), labelWriterAppID, heldLabel, l.event(), l.when())
			failed = true
			break
		}
		if !failed && unsure >= 0 {
			out.unread("#%d's unread decision at %s in a gap in another pull request's facts cannot be ordered against App %d's %s",
				row.Number, decided.at.Format(time.RFC3339Nano), labelWriterAppID, events[unsure].what())
		}
	}
	written := 0
	for _, w := range r.LabelWrites {
		if within(w.WrittenAt, day, end) {
			written++
		}
	}
	out.summary = append(out.summary, fmt.Sprintf("the CI gate wrote %d labels that day; %d changed decisions were held to its label", written, len(checked)))
}

type placedLabel struct {
	labeled, app, unnamed bool
	second, writtenBy     time.Time
	decidedAfter          time.Time
}

func (l placedLabel) event() string {
	if l.labeled {
		return "labeled"
	}
	return "unlabeled"
}

func (l placedLabel) when() string {
	return l.second.Format(time.RFC3339)
}

func (l placedLabel) what() string {
	if l.unnamed {
		return fmt.Sprintf("%s event at %s with no label name", l.event(), l.when())
	}
	return fmt.Sprintf("%s %s at %s", heldLabel, l.event(), l.when())
}

func (l placedLabel) side(t time.Time) int {
	switch {
	case !l.decidedAfter.IsZero() && !t.Before(l.decidedAfter):
		return -1
	case !l.writtenBy.IsZero() && l.writtenBy.Before(t):
		return -1
	case !l.second.Add(time.Second).After(t):
		return -1
	case !l.second.Before(t):
		return 1
	}
	return 0
}

type anyLabel struct {
	source sourceEvent
	placed bool
	upto   int
}

func (r *verdictTimeRecord) placedLabels(p *dayPull, branch []repoActivity, own []journalRow) []placedLabel {
	var labels []placedLabel
	var events []anyLabel
	for _, e := range p.IssueEvents {
		if e.Event != "labeled" && e.Event != "unlabeled" {
			continue
		}
		unnamed := e.Label == nil || e.Label.Name == ""
		placed := unnamed || e.Label.Name == heldLabel
		events = append(events, anyLabel{source: p.issueSource(branch, e), placed: placed})
		if placed {
			labels = append(labels, placedLabel{labeled: e.Event == "labeled", app: e.App != nil && e.App.ID == labelWriterAppID, unnamed: unnamed, second: e.CreatedAt})
		}
	}
	slices.SortStableFunc(labels, func(a, b placedLabel) int { return a.second.Compare(b.second) })
	slices.SortStableFunc(events, func(a, b anyLabel) int { return a.source.at.Compare(b.source.at) })
	upto := 0
	for i := range events {
		if events[i].placed {
			upto++
		}
		events[i].upto = upto
	}
	type slot struct {
		action string
		second int64
	}
	journal := map[slot][]int{}
	for j, w := range r.LabelWrites {
		if w.Number == p.Number && w.Outcome == "written" {
			journal[slot{w.Action, w.WrittenAt.Unix()}] = append(journal[slot{w.Action, w.WrittenAt.Unix()}], j)
		}
	}
	used := map[int]bool{}
	for k := range labels {
		l, action := &labels[k], "remove"
		if l.labeled {
			action = "add"
		}
		if !l.app || l.unnamed {
			continue
		}
		var open []int
		for _, j := range journal[slot{action, l.second.Unix()}] {
			if !used[j] {
				open = append(open, j)
			}
		}
		if len(open) == 1 {
			used[open[0]], l.writtenBy = true, r.LabelWrites[open[0]].WrittenAt
		}
	}
	first := make([]time.Time, len(labels)+1)
	decisions := map[int64][]journalRow{}
	for _, row := range own {
		decisions[row.DecidedAt.UnixNano()] = append(decisions[row.DecidedAt.UnixNano()], row)
	}
	for _, rows := range decisions {
		at, n := *rows[0].DecidedAt, followedBy(events, rows)
		if n > 0 && (first[n].IsZero() || at.Before(first[n])) {
			first[n] = at
		}
	}
	var after time.Time
	for k := len(labels) - 1; k >= 0; k-- {
		if f := first[k+1]; !f.IsZero() && (after.IsZero() || f.Before(after)) {
			after = f
		}
		labels[k].decidedAfter = after
	}
	return labels
}

func followedBy(events []anyLabel, rows []journalRow) int {
	var sets [][]int
	var ends []int
	for _, row := range rows {
		var set []int
		from, _ := slices.BinarySearchFunc(events, row.EventAt.Add(-verdictJoinSlack), func(e anyLabel, t time.Time) int { return e.source.at.Compare(t) })
		for i := from; i < len(events) && !events[i].source.at.After(row.EventAt.Add(verdictJoinSlack)); i++ {
			if _, ok := joinGap(events[i].source, row); ok {
				set = append(set, i)
			}
		}
		if len(set) > 0 {
			sets, ends = append(sets, set), append(ends, set...)
		}
	}
	if len(sets) == 0 {
		return 0
	}
	slices.Sort(ends)
	for _, i := range slices.Compact(ends) {
		if distinct(sets, i+1) {
			return events[i].upto
		}
	}
	n := 0
	for _, set := range sets {
		n = max(n, events[set[0]].upto)
	}
	return n
}

func distinct(sets [][]int, below int) bool {
	owner := map[int]int{}
	var take func(row int, tried map[int]bool) bool
	take = func(row int, tried map[int]bool) bool {
		for _, i := range sets[row] {
			if i >= below || tried[i] {
				continue
			}
			tried[i] = true
			if other, ok := owner[i]; !ok || take(other, tried) {
				owner[i] = row
				return true
			}
		}
		return false
	}
	for row := range sets {
		if !take(row, map[int]bool{}) {
			return false
		}
	}
	return true
}

type heldAt struct {
	labels []placedLabel
	t      time.Time
	lo, hi int
}

func placeAt(labels []placedLabel, t time.Time) heldAt {
	h := heldAt{labels: labels, t: t, hi: len(labels)}
	for k, l := range labels {
		switch l.side(t) {
		case -1:
			h.lo = max(h.lo, k+1)
		case 1:
			h.hi = min(h.hi, k)
		}
	}
	return h
}

func (h heldAt) side(w int) int {
	if w < h.lo {
		return -1
	}
	return h.labels[w].side(h.t)
}

func (h heldAt) walk(at func(c, state, cause int)) {
	state, cause := 1, -1
	for c := 0; c <= h.hi; c++ {
		if c > 0 {
			bit, l := 1, h.labels[c-1]
			if l.labeled {
				bit = 2
			}
			switch {
			case !l.unnamed:
				state, cause = bit, -1
			case state|bit != state:
				state, cause = state|bit, c-1
			}
		}
		if c >= h.lo {
			at(c, state, cause)
		}
	}
}

func (h heldAt) labeled() (labeled, known bool, unnamed int) {
	seen := 0
	unnamed = -1
	h.walk(func(_, state, cause int) {
		seen |= state
		if state == 3 {
			unnamed = cause
		}
	})
	return seen == 2, seen != 3, unnamed
}

func (h heldAt) answered(soon, stop heldAt, held bool) (met, missed bool, unsure int) {
	want := 1
	if held {
		want = 2
	}
	met, missed, unsure = true, true, -1
	h.walk(func(c, state, _ int) {
		if state == want {
			missed = false
			return
		}
		late := -1
		for i := c; i < max(c, stop.hi); i++ {
			if l := h.labels[i]; l.app && l.labeled == held {
				missed = false
				if !l.unnamed && i < max(c, soon.lo) {
					return
				}
				if late < 0 {
					late = i
				}
			}
		}
		met = false
		if unsure < 0 {
			unsure = late
		}
	})
	return met, missed, unsure
}
