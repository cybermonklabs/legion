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
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func verdictTimeCommand() subcommand {
	command := newSubcommand("verdict-time", "Reports the 95th percentile of the time from each source event that can change a fact of a verdict to Dispatch's journaled decision, over one UTC day, and sets no limit on that time. An event's time is GitHub's for a GitHub event and Dispatch's for a change of rank, issue or group. FAIL only where a time cannot be read: an unread source, an event with no time, an event with no journal row or no decision, a decision with no time, a recorded time whose text is no RFC 3339 time, or an independent source manifest that differs from the events read. UNKNOWN for a day with no event.\nEvidence: an independent source manifest for the full UTC day, the merge-window decision journal, GitHub repository activity from just before the day, issue events, reviews, checks required at each head, the Dispatch event log, plan and acceptance writes of the day and of the days before and after it, design-gate changes, stagings by start and end day, and the pull requests credited to the issues named by those sources.\nA live run requires --repo, --day and --source-manifest. Without --branch it reads the repository's default branch from GitHub; a ruleset that selects ~DEFAULT_BRANCH is read as selecting the branch, so give --branch only the default branch. Without --merge-bot-app-id, the bot's App is the one App the branch's rules in force on the day take "+checknames.MergeBotCheck+" from; rules that take "+checknames.MergeBotCheck+" from more than one App fail the day. A live run records the branch and the App. A replay reads them from the record; a flag that names another value is UNKNOWN.",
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
)

var (
	journalIssueEvents = []string{"base_ref_changed", "closed", "reopened", "convert_to_draft", "ready_for_review",
		"labeled", "unlabeled", "review_dismissed"}
	reviewKinds       = map[string]string{"APPROVED": "approved", "CHANGES_REQUESTED": "changes_requested"}
	mainPushTypes     = []string{"push", "force_push", "pr_merge", "merge_queue_merge"}
	rankFields        = []string{"rank", "priority", "resolved_priority", "priority_from", "parent"}
	attributionEvent  = model.IssuePullRequestAttributionChanged.Type()
	journalEventTypes = []string{"issue.updated", attributionEvent, "result.recorded", "result.retracted"}
)

type verdictTimeRecord struct {
	Repo string `json:"repo"`
	Day  string `json:"day"`
	verdictTimeTarget
	Decisions         []journalRow       `json:"decisions"`
	ReadErrors        []string           `json:"read_errors,omitempty"`
	DesignGateChanges []designGateChange `json:"design_gate_changes"`
	WorkflowChanges   []workflowChange   `json:"workflow_changes"`
	// AdjacentWorkflowChanges are the workflow writes of the day before and the day after. A
	// node's write near midnight shares its source ID with any write of the node beside it, so the
	// row of either can lie within the join slack of the other.
	AdjacentWorkflowChanges []workflowChange       `json:"adjacent_workflow_changes"`
	Events                  []dispatchEvent        `json:"events"`
	IssueAssociations       map[string][]issuePull `json:"issue_associations"`
	SourceManifest          []verdictManifestEvent `json:"source_manifest"`
	SourceManifestPath      string                 `json:"source_manifest_path,omitempty"`
	SourceManifestSHA256    string                 `json:"source_manifest_sha256,omitempty"`
	IssuePulls              map[string]*issuePull  `json:"issue_pulls"`
	StagingsStarted         []stagingSpan          `json:"stagings_started"`
	StagingsEnded           []stagingSpan          `json:"stagings_ended"`
	// StagingsBuilt are the stagings whose build Dispatch recorded on the day: a build that leaves
	// members out ends their group, also in a staging that started the day before and has not ended.
	StagingsBuilt []stagingSpan             `json:"stagings_built"`
	Activity      []repoActivity            `json:"activity"`
	HeadActivity  map[string][]repoActivity `json:"head_activity,omitempty"`
	Rulesets      []dayRuleset              `json:"rulesets"`
	PullRequests  []dayPull                 `json:"pull_requests"`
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

const peerReadDecisionKind = "peer_read_decision"

func (row journalRow) peerReadDecision() bool {
	return row.Source == "dispatch" && row.Kind == peerReadDecisionKind
}

func (r *verdictTimeRecord) derivedRowFaults() []string {
	var faults []string
	for _, row := range r.Decisions {
		if row.peerReadDecision() && (row.DecidedAt == nil || !row.DecidedAt.Equal(row.EventAt)) {
			decided := "no decided_at"
			if row.DecidedAt != nil {
				decided = "decided_at " + row.DecidedAt.Format(time.RFC3339Nano)
			}
			faults = append(faults, fmt.Sprintf("the derived %s row of #%d at event_at %s has %s, not its event_at",
				peerReadDecisionKind, row.Number, row.EventAt.Format(time.RFC3339Nano), decided))
		}
	}
	return faults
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
	BuiltAt   *time.Time `json:"built_at"`
	Members   []pullHead `json:"members"`
	Left      []pullHead `json:"left"`
}

func (s stagingSpan) buildLeft() []pullHead {
	var left []pullHead
	for _, l := range s.Left {
		if !slices.Contains(s.Members, l) && !slices.Contains(left, l) {
			left = append(left, l)
		}
	}
	return left
}

func (r *verdictTimeRecord) builtStagings() []stagingSpan {
	var built []stagingSpan
	for _, staging := range slices.Concat(r.StagingsStarted, r.StagingsEnded, r.StagingsBuilt) {
		if len(staging.buildLeft()) > 0 && !slices.ContainsFunc(built, func(b stagingSpan) bool { return b.ID == staging.ID }) {
			built = append(built, staging)
		}
	}
	return built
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

// movesHead reports whether entry, an activity entry of ref, puts a commit on it. Every entry of
// a branch does but its deletion, whatever its type: GitHub sends a push, a force push and a merge
// of another pull request into a pull request's branch alike as a synchronize of that pull request.
func movesHead(entry repoActivity, ref string) bool {
	return entry.Ref == ref && !commitid.Zero(entry.After)
}

func (p dayPull) pushes(activity []repoActivity) []repoActivity {
	var pushes []repoActivity
	ref := "refs/heads/" + p.HeadRef
	for _, entry := range activity {
		if movesHead(entry, ref) &&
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
			if !commitid.Zero(push.Before) {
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

// headsAt gives each head the pull request may have had at t: its head then, and the commits before
// and after each move of its branch that GitHub gives in t's second, which may have come before or
// after t.
func (p dayPull) headsAt(pushes []repoActivity, t time.Time) []string {
	heads := []string{p.headAt(pushes, t)}
	for _, push := range pushes {
		if push.Timestamp.Truncate(time.Second).Equal(t.Truncate(time.Second)) {
			heads = append(heads, push.Before, push.After)
		}
	}
	slices.Sort(heads)
	return slices.DeleteFunc(slices.Compact(heads), func(head string) bool { return commitid.Zero(head) })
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
	// shared names the events that may share this event's journal rows, as a key of the record's
	// sharers: each push of a commit to one branch shares the commit, each write of a workflow node,
	// which Dispatch journals at every write, shares the node, and each event GitHub gives no ID
	// shares its kind and pull request. It is empty for an ID that names one event.
	shared string
	// heads are the heads an event GitHub gives no ID may have had (headsAt), any of which its row
	// may name. head is the one it had after every move of the branch in its second.
	heads []string
}

func pushShared(number int, head string) string { return fmt.Sprintf("push #%d %s", number, head) }

func workflowShared(node string) string { return "workflow write " + node }

func issueShared(number int, kind string) string {
	return fmt.Sprintf("issue event #%d %s", number, kind)
}

// sharers gives, for each shared key, the times of the events that may share it on any day the
// record holds, so that a row of that key is the row of the one of them that may have written it
// (owners). They are each push of a commit to a branch that the activity holds from the second its
// pull request opened, whether or not the pull request was open then, as GitHub gives a push and a
// close only to the second (a move of the branch in an earlier second came before the pull request
// existed, so Dispatch wrote no row of it for that move); the opening of each pull request at each
// head it may have had, as a push GitHub gives in the opening's second may have come before or
// after it; each journalled issue event of each pull request, at any head; and each write of a
// workflow node, of the day and of the days before and after it. A time too many only refuses a
// row; a time too few can give an event another event's row.
func (r *verdictTimeRecord) sharers(pushes map[int][]repoActivity) map[string][]time.Time {
	times := map[string][]time.Time{}
	add := func(key string, at time.Time) { times[key] = append(times[key], at) }
	for _, entry := range r.Activity {
		if entry.Ref == "refs/heads/"+r.Branch && slices.Contains(mainPushTypes, entry.ActivityType) {
			add(pushShared(0, entry.After), entry.Timestamp)
		}
	}
	for _, p := range r.PullRequests {
		for _, entry := range r.activityOf(p) {
			if movesHead(entry, "refs/heads/"+p.HeadRef) && !entry.Timestamp.Before(p.CreatedAt.Truncate(time.Second)) {
				add(pushShared(p.Number, entry.After), entry.Timestamp)
			}
		}
		for _, head := range p.headsAt(pushes[p.Number], p.CreatedAt) {
			add(pushShared(p.Number, head), p.CreatedAt)
		}
		for _, e := range p.IssueEvents {
			if slices.Contains(journalIssueEvents, e.Event) {
				add(issueShared(p.Number, e.Event), e.CreatedAt)
			}
		}
	}
	for _, change := range slices.Concat(r.WorkflowChanges, r.AdjacentWorkflowChanges) {
		add(workflowShared(change.Node), change.ChangedAt)
	}
	return times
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
	for _, fault := range r.derivedRowFaults() {
		out.unread("%s", fault)
	}
	if len(out.failures) > 0 || len(out.unknown) > 0 {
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
	sharers := r.sharers(pushes)
	used := make([]bool, len(r.Decisions))
	counts := map[string]int{}
	var times []time.Duration
	var largest time.Duration
	var slowest sourceEvent
	for _, event := range events {
		counts[event.source]++
		i := joinRow(event, r.Decisions, used, sharers[event.shared])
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
		{"design-gate changes", r.DesignGateChanges != nil}, {"workflow changes", r.WorkflowChanges != nil},
		{"workflow changes of the day before and the day after", r.AdjacentWorkflowChanges != nil}, {"event log", r.Events != nil},
		{"issue pull requests", r.IssueAssociations != nil || r.IssuePulls != nil}, {"stagings by start day", r.StagingsStarted != nil},
		{"stagings by end day", r.StagingsEnded != nil}, {"stagings by build day", r.StagingsBuilt != nil},
		{"repository activity", r.Activity != nil},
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
	for _, change := range slices.Concat(r.WorkflowChanges, r.AdjacentWorkflowChanges) {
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
	for _, staging := range r.builtStagings() {
		var built time.Time
		if staging.BuiltAt != nil {
			built = *staging.BuiltAt
		}
		missing(built, "the build of group %s", staging.ID)
	}
	return unread
}

func (r *verdictTimeRecord) githubEvents(day, end time.Time, pushes map[int][]repoActivity) []sourceEvent {
	inDay := func(t time.Time) bool { return within(t, day, end) }
	var events []sourceEvent
	for _, entry := range r.Activity {
		if entry.Ref == "refs/heads/"+r.Branch && slices.Contains(mainPushTypes, entry.ActivityType) && inDay(entry.Timestamp) {
			events = append(events, sourceEvent{source: "github", kind: "main_push", sourceID: entry.After, head: entry.After, at: entry.Timestamp, shared: pushShared(0, entry.After)})
		}
	}
	for _, p := range r.PullRequests {
		branch := pushes[p.Number]
		push := func(head string, at time.Time) sourceEvent {
			return sourceEvent{source: "github", kind: "push", sourceID: head, head: head, number: p.Number, at: at, shared: pushShared(p.Number, head)}
		}
		if inDay(p.CreatedAt) {
			head, later := r.opening(p, branch)
			events = append(events, push(head, p.CreatedAt))
			for _, entry := range later {
				events = append(events, push(entry.After, entry.Timestamp))
			}
		}
		for _, entry := range branch {
			if entry.Timestamp.After(p.CreatedAt) && !sameSecond(entry.Timestamp, p.CreatedAt) && p.open(entry.Timestamp) && inDay(entry.Timestamp) {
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

func sameSecond(a, b time.Time) bool { return a.Truncate(time.Second).Equal(b.Truncate(time.Second)) }

// opening gives the head p opened at and the moves of its branch that came after the opening in
// its second, each a push of p. GitHub gives a move and an opening only to the second, so a move in
// the opening's second may have come before it, as when a branch is pushed and its pull request
// opened at once, or after it. Dispatch journals the opening at the head p opened at: p opened at
// the head before the first move of that second whose earlier commit has a push row of p within
// the join slack of the opening, and with no such row, at the head after every move of that second.
func (r *verdictTimeRecord) opening(p dayPull, branch []repoActivity) (string, []repoActivity) {
	var moves []repoActivity
	for _, push := range branch {
		if sameSecond(push.Timestamp, p.CreatedAt) {
			moves = append(moves, push)
		}
	}
	journalled := func(head string) bool {
		return slices.ContainsFunc(r.Decisions, func(row journalRow) bool {
			return row.Source == "github" && row.Kind == "push" && row.Number == p.Number && row.SourceID == head &&
				row.EventAt.Sub(p.CreatedAt).Abs() <= verdictJoinSlack
		})
	}
	for i, move := range moves {
		if !commitid.Zero(move.Before) && journalled(move.Before) {
			return move.Before, moves[i:]
		}
	}
	if len(moves) > 0 {
		return moves[len(moves)-1].After, nil
	}
	return p.headAt(branch, p.CreatedAt), nil
}

// issueSource is the source event of e, an issue event of p. GitHub gives it no ID but a
// dismissal's review, so its row is the row of the one event of its kind on p that may have written
// it, and may name any head p may have had in its second.
func (p dayPull) issueSource(branch []repoActivity, e issueEvent) sourceEvent {
	event := sourceEvent{source: "github", kind: e.Event, head: p.headAt(branch, e.CreatedAt), number: p.Number, at: e.CreatedAt}
	if e.DismissedReview != nil {
		event.sourceID = strconv.FormatInt(e.DismissedReview.ReviewID, 10)
	} else {
		event.shared, event.heads = issueShared(p.Number, e.Event), p.headsAt(branch, e.CreatedAt)
	}
	return event
}

func (r *verdictTimeRecord) dispatchEvents(day, end time.Time, pulls map[int]*dayPull, pushes map[int][]repoActivity) ([]sourceEvent, error) {
	inDay := func(t time.Time) bool { return within(t, day, end) }
	var events []sourceEvent
	on := func(kind, id, shared string, numbers []int, at time.Time) {
		slices.Sort(numbers)
		for _, number := range slices.Compact(numbers) {
			if p := pulls[number]; p != nil && p.open(at) {
				events = append(events, sourceEvent{source: "dispatch", kind: kind, sourceID: id, head: p.headAt(pushes[number], at), number: number, at: at, shared: shared})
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
			on(kind, strconv.FormatInt(e.ID, 10), "", numbers, e.CreatedAt)
		}
	}
	for _, change := range r.DesignGateChanges {
		if inDay(change.ChangedAt) {
			numbers, err := pullsOf(change.ChangedAt, change.Issue)
			if err != nil {
				return nil, err
			}
			on("design_gate", strconv.FormatInt(change.ID, 10), "", numbers, change.ChangedAt)
		}
	}
	for _, change := range r.WorkflowChanges {
		if inDay(change.ChangedAt) {
			numbers, err := pullsOf(change.ChangedAt, change.Issue)
			if err != nil {
				return nil, err
			}
			on("result", change.Node, workflowShared(change.Node), numbers, change.ChangedAt)
		}
	}
	group := func(kind, id string, members []pullHead, at time.Time) {
		for _, member := range members {
			events = append(events, sourceEvent{source: "dispatch", kind: kind, sourceID: id, head: member.Head, number: member.Number, at: at})
		}
	}
	for _, staging := range r.StagingsStarted {
		if inDay(staging.StartedAt) {
			group("group_started", staging.ID, slices.Concat(staging.Members, staging.buildLeft()), staging.StartedAt)
		}
	}
	for _, staging := range r.StagingsEnded {
		if staging.EndedAt != nil && inDay(*staging.EndedAt) {
			group("group_ended", staging.ID, staging.Members, *staging.EndedAt)
		}
	}
	for _, staging := range r.builtStagings() {
		if staging.BuiltAt != nil && inDay(*staging.BuiltAt) {
			group("group_ended", staging.ID, staging.buildLeft(), *staging.BuiltAt)
		}
	}
	return events, nil
}

// joinRow picks the journal row of event among the rows not yet used: the nearest row that can be
// event's. sharers are the times of the events that may share event's rows, when they are shared:
// a row of a shared key is event's only when event is the one event of the key that may have
// written it (owners).
func joinRow(event sourceEvent, rows []journalRow, used []bool, sharers []time.Time) int {
	best, gap := -1, time.Duration(0)
	for i, row := range rows {
		d, ok := joinGap(event, row)
		if ok && (event.shared != "" || event.sourceID == "") {
			key := slices.DeleteFunc(slices.Clone(rows), func(other journalRow) bool {
				return other.Source != row.Source || other.Kind != row.Kind || other.Number != row.Number ||
					event.sourceID != "" && other.SourceID != row.SourceID
			})
			at := owners(row, key, sharers)
			ok = d <= verdictJoinSlack && len(at) > 0 && !slices.ContainsFunc(at, func(t time.Time) bool { return !t.Equal(event.at) })
		}
		if ok && !used[i] && (best < 0 || d < gap) {
			best, gap = i, d
		}
	}
	return best
}

// joinGap reports how far row lies from event and whether row can be event's journal row at all.
// A row decided before the event is another event's: a decision is at or after its event. An
// event with a source ID joins only a row of that ID, as Dispatch journals the ID of each event
// that has one (the decisions route's contract). An ID that names one event, such as a review's, a
// check run's or a Dispatch event's, joins its row whatever the row's time: Dispatch stamps some
// rows with the time it received the event, such as a review's dismissal, which can come well after
// GitHub's time. An event GitHub gives no ID, such as a conversion to draft, joins a row of a head
// it may have had, which Dispatch stamps with the pull request's update time. A shared ID, such as
// each push of one commit or each write of one workflow node, names more than one event, and so
// does an event with no ID, whose row any event of its kind on its pull request may have written;
// joinRow decides which of them a row of such a key is.
func joinGap(event sourceEvent, row journalRow) (time.Duration, bool) {
	if row.Source != event.source || row.Kind != event.kind || row.Number != event.number {
		return 0, false
	}
	if row.DecidedAt != nil && !row.DecidedAt.IsZero() && row.DecidedAt.Before(event.at) {
		return 0, false
	}
	d := row.EventAt.Sub(event.at).Abs()
	switch {
	case event.sourceID != "" && row.SourceID != event.sourceID:
		return 0, false
	case event.sourceID == "" && row.Head != event.head && !slices.Contains(event.heads, row.Head):
		return 0, false
	}
	return d, true
}

// rowWindow gives the times of the events that may have written row, a row of a shared key: within
// the join slack of its time, before or after, and not after its decision.
func rowWindow(row journalRow) (time.Time, time.Time) {
	lo, hi := row.EventAt.Add(-verdictJoinSlack), row.EventAt.Add(verdictJoinSlack)
	if row.DecidedAt != nil && !row.DecidedAt.IsZero() && row.DecidedAt.Before(hi) {
		hi = *row.DecidedAt
	}
	return lo, hi
}

// owners gives the times of the events among sharers that may have written row, one of the rows
// of a shared key: each event in row's window (rowWindow) such that the other rows of the key
// stamped before row can each be another event's at or before it, and those stamped after row
// another event's at or after it. Dispatch journals the events of a key in the order they came,
// with each row's own event's time, so a row's event leaves room for the rows on either side of
// it. Rows no event of the key may have written, and rows stamped at row's time, are left out;
// leaving a row out can only add owners.
func owners(row journalRow, rows []journalRow, sharers []time.Time) []time.Time {
	events := slices.SortedFunc(slices.Values(sharers), time.Time.Compare)
	fits := func(r journalRow, at time.Time) bool {
		lo, hi := rowWindow(r)
		return !at.Before(lo) && !at.After(hi)
	}
	deadline := func(r journalRow) time.Time {
		_, hi := rowWindow(r)
		return hi
	}
	var before, after []journalRow
	for _, other := range rows {
		if !slices.ContainsFunc(events, func(at time.Time) bool { return fits(other, at) }) {
			continue
		}
		switch other.EventAt.Compare(row.EventAt) {
		case -1:
			before = append(before, other)
		case 1:
			after = append(after, other)
		}
	}
	// Rows stamped together keep no order between them: the one whose window closes first takes
	// the earlier event.
	slices.SortFunc(before, func(a, b journalRow) int {
		return cmp.Or(a.EventAt.Compare(b.EventAt), deadline(a).Compare(deadline(b)))
	})
	slices.SortFunc(after, func(a, b journalRow) int {
		return cmp.Or(b.EventAt.Compare(a.EventAt), deadline(b).Compare(deadline(a)))
	})
	var times []time.Time
	for c, at := range events {
		if fits(row, at) && placeRows(before, events, c, at, false) && placeRows(after, events, c, at, true) {
			times = append(times, at)
		}
	}
	return times
}

// placeRows reports whether rows, in order, can each be a distinct event among events other than
// the c-th, keeping that order: rows stamped before the c-th event's row on events at or before at,
// earliest first, or with later, rows stamped after it on events at or after at, latest first.
// Each row takes the first event of its window that the rows before it left, which leaves the most
// room to the rows after it.
func placeRows(rows []journalRow, events []time.Time, c int, at time.Time, later bool) bool {
	var pool []time.Time
	for k, t := range events {
		if k != c && (later && !t.Before(at) || !later && !t.After(at)) {
			pool = append(pool, t)
		}
	}
	if later {
		slices.Reverse(pool)
	}
	next := 0
	for _, row := range rows {
		lo, hi := rowWindow(row)
		for next < len(pool) && (!later && pool[next].Before(lo) || later && pool[next].After(hi)) {
			next++
		}
		if next == len(pool) || !later && pool[next].After(hi) || later && pool[next].Before(lo) {
			return false
		}
		next++
	}
	return true
}

func nearestRank(sorted []time.Duration, q float64) time.Duration {
	return sorted[max(int(math.Ceil(q*float64(len(sorted))))-1, 0)]
}
