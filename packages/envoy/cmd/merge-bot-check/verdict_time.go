package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"math"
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
	Decisions []journalRow `json:"decisions"`
	// LabelWrites are the label writes of the day; null where the labels route did not answer.
	// LabelsAbsent says the route answered 404, and LabelWriter is then the state of the pull
	// request that adds the label writer, which says whether a build of Dispatch could write labels.
	LabelWrites  []labelWrite `json:"label_writes"`
	LabelsAbsent bool         `json:"labels_absent,omitempty"`
	LabelWriter  *labelWriter `json:"label_writer,omitempty"`
	// ReadErrors are the reasons each source the collection could not read was not read.
	ReadErrors        []string           `json:"read_errors,omitempty"`
	DesignGateChanges []designGateChange `json:"design_gate_changes"`
	// WorkflowChanges are the day's writes of issues' plans and acceptance runs, which append no
	// event.
	WorkflowChanges   []workflowChange       `json:"workflow_changes"`
	Events            []dispatchEvent        `json:"events"`
	IssueAssociations map[string][]issuePull `json:"issue_associations,omitempty"`
	SourceManifest    []verdictManifestEvent `json:"source_manifest,omitempty"`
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

// labelWriterRepo and labelWriterPull name the pull request that adds the CI gate's label writer
// and its route, GET /api/v2/merge-window/labels. Its state classifies only a 404 from that route.
const (
	labelWriterRepo = "cybermonklabs/legion"
	labelWriterPull = 11123
)

type labelWriter struct {
	PullRequest int        `json:"pull_request"`
	State       string     `json:"state"`
	MergedAt    *time.Time `json:"merged_at"`
}

// labelReading says how the check takes the day's label writes. Where the labels route answered,
// its writes are judged. Where it answered 404, the label writer's pull request says why: before
// it merged no build of Dispatch wrote a label, so no label write is judged (note); after it
// merged, or where it closed unmerged so that the writer's pull request is not known, the day
// is UNKNOWN (unknown). Any other failure of the route is UNKNOWN.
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

// dispatchEvent is an event of Dispatch's log that can change a verdict, with the payload fields
// that say which.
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
	if len(r.LabelWrites) == 0 {
		out.summary = append(out.summary, "the CI gate wrote no label that day, so no label write is required")
		return out
	}
	r.checkLabelWrites(day, end, pulls, &out)
	return out
}

// unread names each source the record holds no reading of. labelReading judges the labels.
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
		_, legacy := r.IssuePulls[issue]
		pulls, read := r.IssueAssociations[issue]
		if !legacy && (!read || pulls == nil) {
			unread = append(unread, "the pull requests of "+issue)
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
