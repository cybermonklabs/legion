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

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func verdictTimeCommand() subcommand {
	command := newSubcommand("verdict-time", "Checks that Dispatch decides each source event within 30 seconds at the 95th percentile. While the label writer is deployed, checks the required held-label state or a qualifying App repair for each decision, including unchanged verdicts. Checks that the App leaves the held label alone during a peer-read gap. Unresolved label evidence gives UNKNOWN.\nEvidence: an independent source manifest for the full UTC day, the merge-window decisions and label-write journals, GitHub repository activity, issue events, reviews, checks required at each head, the Dispatch event log, plan and acceptance writes, design-gate changes, stagings by start and end day, and the pull requests credited to the issues named by those sources.\nA live run requires --repo, --branch (the branch the bot merges into; give the repository's default branch when a ruleset selects ~DEFAULT_BRANCH) and --merge-bot-app-id (the App that posts the bot check and writes the held label), and records them. A replay reads them from the record; a flag that names another value is UNKNOWN.",
		collectVerdictTime, checkVerdictTime)
	command.flags = func(fs *flag.FlagSet, o *options) {
		fs.StringVar(&o.sourceManifest, "source-manifest", "", "JSON file with repo, day and every independently captured source event for that UTC day; required for a live verdict")
		fs.StringVar(&o.day, "day", "", "UTC date, YYYY-MM-DD")
		fs.StringVar(&o.verdictTime.Branch, "branch", "", "branch the bot merges into, without refs/heads/; required for a live run")
		fs.Int64Var(&o.verdictTime.MergeBotAppID, "merge-bot-app-id", 0, "GitHub App ID that posts the bot check and writes the "+heldLabel+" label; required for a live run")
		fs.StringVar(&o.verdictTime.LabelsFrom, "labels-from", "", "RFC 3339 time from which this Dispatch serves the label-write journal, or empty for no cutoff. A day that ended at or before the cutoff expects no label write. A 404 from the labels route gives UNKNOWN for a later day or when the cutoff is unset.")
	}
	command.liveArgs = func(o *options, _ *flag.FlagSet) error {
		if _, err := time.Parse(time.DateOnly, o.day); err != nil {
			return errors.New("--day must be YYYY-MM-DD")
		}
		return o.verdictTime.validate()
	}
	command.replayArgs = func(o *options, fs *flag.FlagSet) error {
		_, labelsFromErr := o.verdictTime.labelsFrom()
		return validateReplayArguments(fs,
			replayArgument{"day", validReplayTime(o.day, time.DateOnly), "be YYYY-MM-DD"},
			replayArgument{"branch", validBranch(o.verdictTime.Branch) == nil, "name a GitHub branch without refs/heads/"},
			replayArgument{"merge-bot-app-id", o.verdictTime.MergeBotAppID > 0, "be a positive GitHub App ID"},
			replayArgument{"labels-from", labelsFromErr == nil, "be empty or an RFC 3339 time"},
		)
	}
	command.prepare = func(data any, o options, fs *flag.FlagSet) error {
		if o.fromFile == "" {
			return nil
		}
		return data.(*verdictTimeRecord).replayTarget(o.verdictTime, fs)
	}
	return command
}

// verdictTimeTarget is the operator's side of a verdict-time read: the branch the bot merges
// into, the App that posts its check and writes the held label, and the time from which this
// Dispatch serves label writes.
type verdictTimeTarget struct {
	Branch        string `json:"branch,omitempty"`
	MergeBotAppID int64  `json:"merge_bot_app_id,omitempty"`
	LabelsFrom    string `json:"labels_from,omitempty"`
}

func (t verdictTimeTarget) validate() error {
	switch {
	case t.Branch == "" || strings.HasPrefix(t.Branch, "-") || strings.HasPrefix(t.Branch, "refs/") || strings.ContainsAny(t.Branch, " \t\r\n~^:?*[\\"):
		return errors.New("--branch must name a GitHub branch without refs/heads/")
	case t.MergeBotAppID <= 0:
		return errors.New("--merge-bot-app-id must be a positive GitHub App ID")
	}
	if _, err := t.labelsFrom(); err != nil {
		return err
	}
	return nil
}

// labelsFrom reads the time this Dispatch began to serve label writes. An unset value gives a
// zero time, which dates no label writer.
func (t verdictTimeTarget) labelsFrom() (time.Time, error) {
	if t.LabelsFrom == "" {
		return time.Time{}, nil
	}
	at, err := time.Parse(time.RFC3339, t.LabelsFrom)
	if err != nil {
		return time.Time{}, errors.New("--labels-from must be an RFC 3339 time")
	}
	return at.UTC(), nil
}

// replayTarget holds a replay to the repository, branch and App the record was read under. A
// flag that names another value is refused. A record made before verdict-time recorded a
// setting takes it from the flag, and without the flag the required settings cannot be judged.
func (r *verdictTimeRecord) replayTarget(flags verdictTimeTarget, fs *flag.FlagSet) error {
	if suppliedFlag(fs, "repo") {
		repo := fs.Lookup("repo").Value.String()
		if !strings.EqualFold(repo, r.Repo) {
			return fmt.Errorf("--repo=%q differs from recorded %q", repo, r.Repo)
		}
	}
	var absent, needed []string
	for _, setting := range []struct {
		flag, name, recorded string
		unrecorded           bool
	}{
		{flag: "day", recorded: r.Day},
		{flag: "branch", name: "branch", recorded: r.Branch, unrecorded: r.Branch == ""},
		{flag: "merge-bot-app-id", name: "merge bot App ID", recorded: strconv.FormatInt(r.MergeBotAppID, 10), unrecorded: r.MergeBotAppID == 0},
	} {
		explicit := suppliedFlag(fs, setting.flag)
		switch {
		case !setting.unrecorded:
			if explicit {
				if value := fs.Lookup(setting.flag).Value.String(); value != setting.recorded {
					return fmt.Errorf("--%s=%q differs from recorded %q", setting.flag, value, setting.recorded)
				}
			}
		case !explicit:
			absent, needed = append(absent, setting.name), append(needed, "--"+setting.flag)
		}
	}
	if len(absent) > 0 {
		return fmt.Errorf("the record holds no %s, so its replay needs %s", strings.Join(absent, " or "), strings.Join(needed, " and "))
	}
	if r.Branch == "" {
		r.Branch = flags.Branch
	}
	if r.MergeBotAppID == 0 {
		r.MergeBotAppID = flags.MergeBotAppID
	}
	if suppliedFlag(fs, "labels-from") {
		if r.LabelsFrom == "" {
			r.LabelsFrom = flags.LabelsFrom
		} else {
			recorded, err := r.labelsFrom()
			if err != nil {
				return err
			}
			if err := matchReplayTime("--labels-from", flags.LabelsFrom, recorded); err != nil {
				return err
			}
		}
	}
	return r.verdictTimeTarget.validate()
}

const (
	verdictTimeLimit = 30 * time.Second
	verdictJoinSlack = 2 * time.Second
	workflowWriteLag = 2 * time.Second
	heldLabel        = "merge-window:held"
)

var (
	journalIssueEvents = []string{"base_ref_changed", "closed", "reopened", "convert_to_draft", "ready_for_review",
		"labeled", "unlabeled", "review_dismissed"}
	reviewKinds       = map[string]string{"APPROVED": "approved", "CHANGES_REQUESTED": "changes_requested"}
	branchPushTypes   = []string{"push", "force_push", "branch_creation"}
	mainPushTypes     = []string{"push", "force_push", "pr_merge", "merge_queue_merge"}
	rankFields        = []string{"rank", "priority", "resolved_priority", "priority_from", "parent"}
	attributionEvent  = model.IssuePullRequestAttributionChanged.Type()
	journalEventTypes = []string{"issue.updated", attributionEvent, "result.recorded", "result.retracted"}
)

type verdictTimeRecord struct {
	Repo string `json:"repo"`
	Day  string `json:"day"`
	verdictTimeTarget
	CollectionStartedAt  time.Time                 `json:"collection_started_at,omitzero"`
	Decisions            []journalRow              `json:"decisions"`
	LabelWrites          []labelWrite              `json:"label_writes"`
	LabelsAbsent         bool                      `json:"labels_absent,omitempty"`
	LabelWriter          *labelWriter              `json:"label_writer,omitempty"`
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

type labelWrite struct {
	Number    int       `json:"number"`
	Head      string    `json:"head"`
	Action    string    `json:"action"`
	WrittenAt time.Time `json:"written_at"`
	Outcome   string    `json:"outcome"`
}

// labelWriter is the state of the label writer's pull request that records made before
// verdict-time judged a 404 from the labels route by the App's own label writes carry. Such a
// record replays by it.
type labelWriter struct {
	PullRequest int        `json:"pull_request"`
	State       string     `json:"state"`
	MergedAt    *time.Time `json:"merged_at"`
}

// labelReading tells whether the day's label writes are judged. A 404 from the labels route
// answers the same way for a Dispatch that serves no label-write journal and for one whose
// journal is broken, so the day's own evidence alone cannot tell them apart: --labels-from says
// when this Dispatch began to serve the journal. A day that ended at or before that time expects
// no label write. A later day, or a day on which the App wrote the held label although the route
// answers 404, is unread. Without the setting the day is unread too.
func (r *verdictTimeRecord) labelReading(end time.Time) (judge bool, unknown, note string) {
	switch {
	case r.LabelWrites != nil:
		return true, "", ""
	case !r.LabelsAbsent:
		return false, "label writes unread", ""
	}
	served, servedErr := r.labelsFrom()
	if servedErr != nil {
		return false, servedErr.Error(), ""
	}
	// A journal start decides a 404 on its own: the operator says from when this Dispatch
	// serves label writes, so an older record's label writer is read only without one.
	if !served.IsZero() && end.After(served) {
		return false, fmt.Sprintf("the labels route answered 404, though this Dispatch serves label writes from %s, before %s ended",
			served.Format(time.RFC3339), r.Day), ""
	}
	if !served.IsZero() {
		// The day ended at or before the start, so this Dispatch served no journal on it and
		// no label write is expected. The App's own writes of the held label say nothing here:
		// it writes the label whether or not a journal records the write.
		return false, "", fmt.Sprintf("the labels route answered 404, and this Dispatch serves label writes only from %s, after %s ended, so no label write is judged",
			served.Format(time.RFC3339), r.Day)
	}
	if r.LabelWriter != nil {
		// Without a start, an older record dates the writer itself, which outranks what the
		// day's label writes imply.
		return r.LabelWriter.reading(end)
	}
	if number, write, found := r.appHeldLabelWrite(end); found {
		return false, fmt.Sprintf("the labels route answered 404, though App %d wrote %s on #%d at %s, before the day ended",
			r.MergeBotAppID, heldLabel, number, write.Format(time.RFC3339Nano)), ""
	}
	return false, fmt.Sprintf("the labels route answered 404, and App %d wrote %s on none of the day's %d pull requests before the day ended, so whether this Dispatch served label writes on %s is not known: --labels-from says from when it does",
		r.MergeBotAppID, heldLabel, len(r.PullRequests), r.Day), ""
}

// appHeldLabelWrite finds the App's earliest write of the held label before end on the day's
// pull requests.
func (r *verdictTimeRecord) appHeldLabelWrite(end time.Time) (number int, at time.Time, found bool) {
	for _, p := range r.PullRequests {
		for _, e := range p.IssueEvents {
			if labelEventKind(e.Event) && e.Label != nil && e.Label.Name == heldLabel && e.App != nil && e.App.ID == r.MergeBotAppID &&
				e.CreatedAt.Before(end) && (!found || e.CreatedAt.Before(at)) {
				number, at, found = p.Number, e.CreatedAt, true
			}
		}
	}
	return number, at, found
}

func (w *labelWriter) reading(end time.Time) (judge bool, unknown, note string) {
	switch {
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
		if entry.Ref == ref && slices.Contains(branchPushTypes, entry.ActivityType) && !commitid.Zero(entry.After) &&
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
	if r.SourceManifestSHA256 != "" {
		out.summary = append(out.summary, fmt.Sprintf("independent source manifest %q SHA-256 %s", r.SourceManifestPath, r.SourceManifestSHA256))
	}
	day, err := time.Parse(time.DateOnly, r.Day)
	if err != nil {
		out.unread("verdict-time day %q is unreadable", r.Day)
		return out
	}
	if err := r.verdictTimeTarget.validate(); err != nil {
		out.unread("the record's branch or merge bot App is unreadable: %v", err)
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
	for _, fault := range r.derivedRowFaults() {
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
		if row.DecidedAt.IsZero() {
			out.unread("invalid decision time for %s", event)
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
	if !judgeLabels && labelsNote == "" {
		return out
	}
	if labelsNote != "" {
		// No journal served the day, so no write row is judged. The day's decisions are still
		// judged from the pull requests' own GitHub events: a decision that changed the verdict
		// with no matching label change on GitHub is a fault whatever served the journal.
		out.summary = append(out.summary, labelsNote)
	}
	out.decisiveFailure = len(out.failures) > 0 && len(out.unknown) == 0
	r.checkLabelWrites(day, end, pulls, pushes, &out, judgeLabels)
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
