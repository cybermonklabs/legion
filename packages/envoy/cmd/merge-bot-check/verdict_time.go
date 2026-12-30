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

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

func verdictTimeCommand() subcommand {
	command := newSubcommand("verdict-time", "Reports the 95th percentile of the time from each source event that can change a fact of a verdict to Dispatch's journaled decision, over one UTC day, and sets no limit on that time. An event's time is GitHub's for a GitHub event and Dispatch's for a change of rank, issue or group. FAIL only where a time cannot be read: an unread source, an event with no time, an event with no journal row or no decision, a decision with no time, a recorded time whose text is no RFC 3339 time, or an independent source manifest that differs from the events read. UNKNOWN for a day with no event.\nEvidence: an independent source manifest for the full UTC day, the merge-window decision journal, GitHub repository activity, issue events, reviews, checks required at each head, the Dispatch event log, plan and acceptance writes, design-gate changes, stagings by start and end day, and the pull requests credited to the issues named by those sources.\nA live run requires --repo, --day and --source-manifest. Without --branch it reads the repository's default branch from GitHub; a ruleset that selects ~DEFAULT_BRANCH is read as selecting the branch, so give --branch only the default branch. Without --merge-bot-app-id, the bot's App is the one App the branch's rules in force on the day take "+checknames.MergeBotCheck+" from; rules that take "+checknames.MergeBotCheck+" from more than one App fail the day. A live run records the branch and the App. A replay reads them from the record; a flag that names another value is UNKNOWN.",
		collectVerdictTime, checkVerdictTime)
	command.flags = func(fs *flag.FlagSet, o *options) {
		fs.StringVar(&o.sourceManifest, "source-manifest", "", "JSON file with repo, day and every independently captured source event for that UTC day; required for a live verdict")
		fs.StringVar(&o.day, "day", "", "UTC date, YYYY-MM-DD")
		fs.StringVar(&o.verdictTime.Branch, "branch", "", "branch the bot merges into, without refs/heads/; a live run without it reads the repository's default branch")
		fs.Int64Var(&o.verdictTime.MergeBotAppID, "merge-bot-app-id", 0, "GitHub App ID that posts the bot check; a live run without it takes the one App the branch's rules take merge-bot from")
	}
	command.liveArgs = func(o *options, fs *flag.FlagSet) error {
		if _, err := time.Parse(time.DateOnly, o.day); err != nil {
			return errors.New("--day must be YYYY-MM-DD")
		}
		return validateReplayArguments(fs,
			replayArgument{"branch", validBranch(o.verdictTime.Branch) == nil, "name a GitHub branch without refs/heads/"},
			replayArgument{"merge-bot-app-id", o.verdictTime.MergeBotAppID > 0, "be a positive GitHub App ID"},
		)
	}
	command.replayArgs = func(o *options, fs *flag.FlagSet) error {
		return validateReplayArguments(fs,
			replayArgument{"day", validReplayTime(o.day, time.DateOnly), "be YYYY-MM-DD"},
			replayArgument{"branch", validBranch(o.verdictTime.Branch) == nil, "name a GitHub branch without refs/heads/"},
			replayArgument{"merge-bot-app-id", o.verdictTime.MergeBotAppID > 0, "be a positive GitHub App ID"},
		)
	}
	command.decodeReplay = decodeVerdictTimeReplay
	command.prepare = func(data any, o options, fs *flag.FlagSet) error {
		r := data.(*verdictTimeRecord)
		if o.fromFile == "" || r.unreadTime != "" {
			return nil
		}
		return r.replayTarget(o.verdictTime, fs)
	}
	// A time the check cannot read fails the day, also beside a day with no event.
	return failingFirst(command)
}

// decodeVerdictTimeReplay reads a recorded day. A time whose text is no RFC 3339 time cannot be
// read, as one with no time cannot: the record keeps the error, and the day fails. Any other error
// leaves the record unread.
func decodeVerdictTimeReplay(raw []byte, data any) (string, error) {
	var collection struct {
		ReadError string `json:"read_error"`
	}
	if err := json.Unmarshal(raw, &collection); err != nil {
		return "", fmt.Errorf("cannot read recorded input: %w", err)
	}
	err := json.Unmarshal(raw, data)
	var parse *time.ParseError
	if err != nil && (errors.As(err, &parse) || strings.Contains(err.Error(), "Time.UnmarshalJSON")) {
		data.(*verdictTimeRecord).unreadTime = err.Error()
		return collection.ReadError, nil
	}
	if err != nil {
		return "", fmt.Errorf("cannot read recorded input: %w", err)
	}
	return collection.ReadError, nil
}

// verdictTimeTarget is the operator's side of a verdict-time read: the branch the bot merges
// into, and the App that posts its check. A live run without them reads them from GitHub.
type verdictTimeTarget struct {
	Branch        string `json:"branch,omitempty"`
	MergeBotAppID int64  `json:"merge_bot_app_id,omitempty"`
}

// validate refuses a branch or App that no record can hold. An unset branch or App is left to
// the record's own reading of them.
func (t verdictTimeTarget) validate() error {
	switch {
	case t.Branch != "" && validBranch(t.Branch) != nil:
		return errors.New("--branch must name a GitHub branch without refs/heads/")
	case t.MergeBotAppID < 0:
		return errors.New("--merge-bot-app-id must be a positive GitHub App ID")
	}
	return nil
}

// replayTarget holds a replay to the repository, branch and App the record was read under. A
// flag that names another value is refused. A record made before verdict-time recorded its
// branch takes it from the flag, and without the flag the day's events cannot be judged. A
// record that holds no App takes it from the flag, or else from its own rules (mergeBotApp).
func (r *verdictTimeRecord) replayTarget(flags verdictTimeTarget, fs *flag.FlagSet) error {
	if suppliedFlag(fs, "repo") {
		repo := fs.Lookup("repo").Value.String()
		if !strings.EqualFold(repo, r.Repo) {
			return fmt.Errorf("--repo=%q differs from recorded %q", repo, r.Repo)
		}
	}
	for _, setting := range []struct {
		flag, recorded string
		unrecorded     bool
	}{
		{flag: "day", recorded: r.Day},
		{flag: "branch", recorded: r.Branch, unrecorded: r.Branch == ""},
		{flag: "merge-bot-app-id", recorded: strconv.FormatInt(r.MergeBotAppID, 10), unrecorded: r.MergeBotAppID == 0},
	} {
		if !setting.unrecorded && suppliedFlag(fs, setting.flag) {
			if value := fs.Lookup(setting.flag).Value.String(); value != setting.recorded {
				return fmt.Errorf("--%s=%q differs from recorded %q", setting.flag, value, setting.recorded)
			}
		}
	}
	// A live run that could not read the default branch recorded why and no branch: its replay
	// fails on that reason, as the run did.
	if r.Branch == "" && len(r.ReadErrors) == 0 && !suppliedFlag(fs, "branch") {
		return errors.New("the record holds no branch, so its replay needs --branch")
	}
	if r.Branch == "" {
		r.Branch = flags.Branch
	}
	if r.MergeBotAppID == 0 {
		r.MergeBotAppID = flags.MergeBotAppID
	}
	return r.verdictTimeTarget.validate()
}

const (
	verdictJoinSlack = 2 * time.Second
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
	Repo string `json:"repo"`
	Day  string `json:"day"`
	verdictTimeTarget
	Decisions            []journalRow              `json:"decisions"`
	ReadErrors           []string                  `json:"read_errors,omitempty"`
	DesignGateChanges    []designGateChange        `json:"design_gate_changes"`
	WorkflowChanges      []workflowChange          `json:"workflow_changes"`
	Events               []dispatchEvent           `json:"events"`
	IssueAssociations    map[string][]issuePull    `json:"issue_associations"`
	SourceManifest       []verdictManifestEvent    `json:"source_manifest"`
	SourceManifestPath   string                    `json:"source_manifest_path,omitempty"`
	SourceManifestSHA256 string                    `json:"source_manifest_sha256,omitempty"`
	IssuePulls           map[string]*issuePull     `json:"issue_pulls"`
	StagingsStarted      []stagingSpan             `json:"stagings_started"`
	StagingsEnded        []stagingSpan             `json:"stagings_ended"`
	Activity             []repoActivity            `json:"activity"`
	HeadActivity         map[string][]repoActivity `json:"head_activity,omitempty"`
	Rulesets             []dayRuleset              `json:"rulesets"`
	PullRequests         []dayPull                 `json:"pull_requests"`
	// unreadTime is the error of a recorded time whose text is no time, which fails the day.
	unreadTime string
}

// journalRow is one decision of Dispatch's journal: the event it decided and when.
type journalRow struct {
	Number    int        `json:"number"`
	Head      string     `json:"head"`
	Kind      string     `json:"kind"`
	Source    string     `json:"source"`
	SourceID  string     `json:"source_id"`
	EventAt   time.Time  `json:"event_at"`
	DecidedAt *time.Time `json:"decided_at"`
}

type pullHead struct {
	Number int    `json:"number"`
	Head   string `json:"head"`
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
	ID              int64     `json:"id"`
	Event           string    `json:"event"`
	CreatedAt       time.Time `json:"created_at"`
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
}

func (e sourceEvent) String() string {
	return fmt.Sprintf("%s %s of #%d at %s (%s)", e.source, e.kind, e.number, e.head, e.at.Format(time.RFC3339Nano))
}

func checkVerdictTime(r *verdictTimeRecord, _ options) result {
	var out result
	if r.unreadTime != "" {
		out.fail("a time in the record cannot be read: %s", r.unreadTime)
		return out
	}
	if r.SourceManifestSHA256 != "" {
		out.summary = append(out.summary, fmt.Sprintf("independent source manifest %q SHA-256 %s", r.SourceManifestPath, r.SourceManifestSHA256))
	}
	day, err := time.Parse(time.DateOnly, r.Day)
	if err != nil {
		out.unread("verdict-time day %q is unreadable", r.Day)
		return out
	}
	end := day.AddDate(0, 0, 1)
	// The check fails only where it cannot read a time. Each reason below leaves a time of the
	// day unread: an event's, or the decision's.
	for _, reason := range r.ReadErrors {
		out.fail("%s", reason)
	}
	if err := r.verdictTimeTarget.validate(); err != nil {
		out.fail("the record's branch or merge bot App is unreadable: %v", err)
		return out
	}
	if r.Branch == "" {
		out.fail("the branch the bot merges into is unread, so the day's pushes to it and the checks its rules require are unread")
		return out
	}
	for _, source := range r.unread() {
		out.fail("%s unread", source)
	}
	for _, fault := range r.rulesetFaults(day) {
		out.fail("%s", fault)
	}
	if app, err := r.mergeBotApp(day, end); err != nil {
		out.fail("%v", err)
	} else {
		r.MergeBotAppID = app
	}
	for _, event := range r.unreadTimes() {
		out.fail("the time of %s cannot be read", event)
	}
	if len(out.failures) > 0 {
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
		out.fail("%v", err)
		return out
	}
	events := append(r.githubEvents(day, end, pushes), dispatch...)
	r.checkManifest(events, day, end, &out)
	if len(events) == 0 {
		out.unread("no event on %s", r.Day)
	}
	if len(out.failures) > 0 || len(out.unknown) > 0 {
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
			out.fail("no journal row for %s, so its decision time cannot be read", event)
			continue
		}
		used[i] = true
		row := r.Decisions[i]
		switch {
		case row.DecidedAt == nil:
			out.fail("no decision for %s, so its decision time cannot be read", event)
			continue
		case row.DecidedAt.IsZero():
			out.fail("the decision time of %s cannot be read", event)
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
		out.summary = append(out.summary, fmt.Sprintf("decision time of %d decided events: 50th percentile %s, 95th percentile %s, largest %s (%s)",
			len(times), nearestRank(times, 0.50), nearestRank(times, 0.95), largest, slowest))
	}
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

// unreadTimes names each source event of the record that holds no time. Such an event is neither
// in the day nor out of it, so its time to a decision cannot be read.
func (r *verdictTimeRecord) unreadTimes() []string {
	var unread []string
	missing := func(at time.Time, format string, args ...any) {
		if at.IsZero() {
			unread = append(unread, fmt.Sprintf(format, args...))
		}
	}
	for _, entry := range r.Activity {
		if entry.Ref == "refs/heads/"+r.Branch {
			missing(entry.Timestamp, "push %d to %s", entry.ID, entry.Ref)
		}
	}
	for _, p := range r.PullRequests {
		missing(p.CreatedAt, "the opening of #%d", p.Number)
		for _, entry := range r.activityOf(p) {
			if entry.Ref == "refs/heads/"+p.HeadRef {
				missing(entry.Timestamp, "push %d to %s of #%d", entry.ID, entry.Ref, p.Number)
			}
		}
		for _, e := range p.IssueEvents {
			if slices.Contains(journalIssueEvents, e.Event) {
				missing(e.CreatedAt, "github %s of #%d (issue event %d)", e.Event, p.Number, e.ID)
			}
		}
		for _, review := range p.Reviews {
			if kind, ok := reviewKinds[strings.ToUpper(review.State)]; ok {
				missing(review.SubmittedAt, "github %s of #%d (review %d)", kind, p.Number, review.ID)
			}
		}
	}
	for _, e := range r.Events {
		if len(e.journalKinds()) > 0 {
			missing(e.CreatedAt, "Dispatch event %d (%s)", e.ID, e.Type)
		}
	}
	for _, change := range r.DesignGateChanges {
		missing(change.ChangedAt, "design-gate change %d of %s", change.ID, change.Issue)
	}
	for _, change := range r.WorkflowChanges {
		missing(change.ChangedAt, "%s write %s of %s", change.Kind, change.Node, change.Issue)
	}
	for _, staging := range r.StagingsStarted {
		missing(staging.StartedAt, "the start of group %s", staging.ID)
	}
	for _, staging := range r.StagingsEnded {
		var ended time.Time
		if staging.EndedAt != nil {
			ended = *staging.EndedAt
		}
		missing(ended, "the end of group %s", staging.ID)
	}
	return unread
}

func (r *verdictTimeRecord) githubEvents(day, end time.Time, pushes map[int][]repoActivity) []sourceEvent {
	inDay := func(t time.Time) bool { return within(t, day, end) }
	var events []sourceEvent
	for _, entry := range r.Activity {
		if entry.Ref == "refs/heads/"+r.Branch && slices.Contains(mainPushTypes, entry.ActivityType) && inDay(entry.Timestamp) {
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
				if run.HeadSHA == span.sha && run.Status == "completed" && within(run.CompletedAt, span.from, span.until) && r.verdictFact(run) {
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
	on := func(kind, id string, numbers []int, at time.Time) {
		slices.Sort(numbers)
		for _, number := range slices.Compact(numbers) {
			if p := pulls[number]; p != nil && p.open(at) {
				events = append(events, sourceEvent{source: "dispatch", kind: kind, sourceID: id, head: p.headAt(pushes[number], at), number: number, at: at})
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
			on(kind, strconv.FormatInt(e.ID, 10), numbers, e.CreatedAt)
		}
	}
	for _, change := range r.DesignGateChanges {
		if inDay(change.ChangedAt) {
			numbers, err := pullsOf(change.ChangedAt, change.Issue)
			if err != nil {
				return nil, err
			}
			on("design_gate", strconv.FormatInt(change.ID, 10), numbers, change.ChangedAt)
		}
	}
	for _, change := range r.WorkflowChanges {
		if inDay(change.ChangedAt) {
			numbers, err := pullsOf(change.ChangedAt, change.Issue)
			if err != nil {
				return nil, err
			}
			on("result", change.Node, numbers, change.ChangedAt)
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

// joinRow picks the journal row of event among the rows not yet used: a row with the event's
// source ID before any other, then the row nearest the event. A row decided before the event is
// another event's, whatever its source ID: a decision is at or after its event. So is a row timed
// after the event beyond the join slack: it is a later write of the same source ID.
func joinRow(event sourceEvent, rows []journalRow, used []bool) int {
	best, gap, bestByID := -1, time.Duration(0), false
	for i, row := range rows {
		d, byID, ok := joinGap(event, row)
		switch {
		case used[i] || !ok:
		case best < 0, byID && !bestByID, byID == bestByID && d < gap:
			best, gap, bestByID = i, d, byID
		}
	}
	return best
}

// commitKeyed reports whether event's source ID is a commit, which every push of that commit
// shares, rather than an ID that names one event.
func commitKeyed(event sourceEvent) bool {
	return event.source == "github" && (event.kind == "push" || event.kind == "main_push")
}

// joinGap reports how far row lies from event, whether the two share a source ID, and whether row
// can be event's journal row at all. One source ID can name more than one event: Dispatch writes a
// workflow run's start and its end with the run's node, and a push's source ID is its commit, which
// every push of that commit shares. A row timed after the event beyond the join slack is a later
// event's, such as the run's end or the next day's push of the commit. A row timed before the event
// may be the event's own on GitHub's clock, as a rank row is, except for a push: a row of the same
// commit timed before this push, beyond the slack, is an earlier push's.
func joinGap(event sourceEvent, row journalRow) (time.Duration, bool, bool) {
	if row.Source != event.source || row.Kind != event.kind || row.Number != event.number {
		return 0, false, false
	}
	if row.DecidedAt != nil && !row.DecidedAt.IsZero() && row.DecidedAt.Before(event.at) {
		return 0, false, false
	}
	if row.EventAt.After(event.at.Add(verdictJoinSlack)) {
		return 0, false, false
	}
	d := row.EventAt.Sub(event.at).Abs()
	if event.sourceID != "" && row.SourceID != "" {
		if commitKeyed(event) && d > verdictJoinSlack {
			return 0, false, false
		}
		return d, true, row.SourceID == event.sourceID
	}
	return d, false, row.Head == event.head && d <= verdictJoinSlack
}

func nearestRank(sorted []time.Duration, q float64) time.Duration {
	return sorted[max(int(math.Ceil(q*float64(len(sorted))))-1, 0)]
}
