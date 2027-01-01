package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The shapes the rehearsal reads. Each is open and holds only the fields a step reads, so a field the
// producer adds is not a gap; TestRehearsalShapesHoldDispatchsPublishedSchemas holds the Dispatch
// shapes to the published schemas.

type rehearsalStagings struct {
	openObject
	Stagings []rehearsalStaging `json:"stagings"`
}

type rehearsalStaging struct {
	openObject
	ID        string            `json:"id"`
	GroupID   string            `json:"group_id"`
	HalfOf    *string           `json:"half_of"`
	BaseSHA   string            `json:"base_sha"`
	SHA       string            `json:"sha"`
	StartedAt time.Time         `json:"started_at"`
	EndedAt   *time.Time        `json:"ended_at"`
	Members   []rehearsalMember `json:"members"`
	Pushes    []rehearsalPush   `json:"pushes"`
	Left      []rehearsalLeft   `json:"left"`
}

type rehearsalMember struct {
	openObject
	Number int    `json:"number"`
	Head   string `json:"head"`
}

type rehearsalPush struct {
	openObject
	N          int       `json:"n"`
	Run        int64     `json:"run"`
	IntendedAt time.Time `json:"intended_at"`
}

// A departure links the comment that tells it as dispatch://<issue>/comment/<id>, where the bot
// wrote one on the member's Dispatch issue.
type rehearsalLeft struct {
	openObject
	Number  int    `json:"number"`
	Head    string `json:"head"`
	Reason  string `json:"reason"`
	Run     int64  `json:"run"`
	Test    string `json:"test"`
	Told    bool   `json:"told"`
	Comment string `json:"comment"`
}

type rehearsalJournal struct {
	openObject
	Entries []rehearsalEntry `json:"entries"`
}

type rehearsalEntry struct {
	openObject
	ID            int64            `json:"id"`
	Staging       string           `json:"staging"`
	Action        string           `json:"action"`
	Layers        []rehearsalLayer `json:"layers"`
	RefusedKind   string           `json:"refused_kind"`
	RefusedReason string           `json:"refused_reason"`
	IntendedAt    time.Time        `json:"intended_at"`
	PostedAt      *time.Time       `json:"posted_at"`
	ConfirmedAt   *time.Time       `json:"confirmed_at"`
	RefusedAt     *time.Time       `json:"refused_at"`
}

type rehearsalLayer struct {
	openObject
	Number   int        `json:"number"`
	Head     string     `json:"head"`
	Commit   string     `json:"commit"`
	LandedAt *time.Time `json:"landed_at"`
}

type rehearsalGroups struct {
	openObject
	Groups []rehearsalGroup `json:"groups"`
}

type rehearsalGroup struct {
	openObject
	ID      string            `json:"id"`
	Mode    string            `json:"mode"`
	Members []rehearsalMember `json:"members"`
}

// A page of an issue's comments, as readDispatchComments keeps all of them: PageOfShapedComment.
type rehearsalDispatchComments struct {
	openObject
	Items *[]rehearsalDispatchComment `json:"items"`
	Total int                         `json:"total"`
}

type rehearsalDispatchComment struct {
	openObject
	ID        string         `json:"id"`
	Author    rehearsalActor `json:"author"`
	Body      string         `json:"body"`
	CreatedAt time.Time      `json:"created_at"`
	DeletedAt *time.Time     `json:"deleted_at"`
}

type rehearsalActor struct {
	openObject
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type rehearsalRepository struct {
	openObject
	DefaultBranch string `json:"default_branch"`
}

type rehearsalPull struct {
	openObject
	Number         int           `json:"number"`
	Merged         bool          `json:"merged"`
	MergedAt       *time.Time    `json:"merged_at"`
	MergeCommitSHA *string       `json:"merge_commit_sha"`
	Head           rehearsalHead `json:"head"`
	Base           rehearsalBase `json:"base"`
}

type rehearsalHead struct {
	openObject
	SHA string `json:"sha"`
	Ref string `json:"ref"`
}

type rehearsalBase struct {
	openObject
	Ref string `json:"ref"`
}

// An event of a pull request's issue, as GitHub's issue events list gives it.
type rehearsalIssueEvent struct {
	openObject
	Event     string    `json:"event"`
	CreatedAt time.Time `json:"created_at"`
}

// A comment on a pull request's conversation, as GitHub's issue comments list gives it.
type rehearsalGitHubComment struct {
	openObject
	ID        int64               `json:"id"`
	User      rehearsalGitHubUser `json:"user"`
	Body      string              `json:"body"`
	CreatedAt time.Time           `json:"created_at"`
}

type rehearsalGitHubUser struct {
	openObject
	Login string `json:"login"`
	Type  string `json:"type"`
}

type rehearsalCommit struct {
	openObject
	SHA     string            `json:"sha"`
	Tree    rehearsalObject   `json:"tree"`
	Parents []rehearsalObject `json:"parents"`
	Message string            `json:"message"`
}

type rehearsalObject struct {
	openObject
	SHA string `json:"sha"`
}

type rehearsalTree struct {
	openObject
	SHA       string               `json:"sha"`
	Tree      []rehearsalTreeEntry `json:"tree"`
	Truncated bool                 `json:"truncated"`
}

type rehearsalTreeEntry struct {
	openObject
	Path string `json:"path"`
	Mode string `json:"mode"`
	Type string `json:"type"`
	SHA  string `json:"sha"`
}

type rehearsalCompare struct {
	openObject
	Status   string `json:"status"`
	AheadBy  int    `json:"ahead_by"`
	BehindBy int    `json:"behind_by"`
}

type rehearsalRun struct {
	openObject
	ID           int64     `json:"id"`
	RunAttempt   int       `json:"run_attempt"`
	HeadSHA      string    `json:"head_sha"`
	Status       string    `json:"status"`
	Conclusion   *string   `json:"conclusion"`
	RunStartedAt time.Time `json:"run_started_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

type rehearsalJob struct {
	openObject
	ID          int64      `json:"id"`
	Name        string     `json:"name"`
	RunAttempt  int        `json:"run_attempt"`
	Status      string     `json:"status"`
	Conclusion  *string    `json:"conclusion"`
	StartedAt   *time.Time `json:"started_at"`
	CompletedAt *time.Time `json:"completed_at"`
}

type rehearsalLog struct {
	openObject
	Entries []rehearsalLogEntry `json:"entries"`
}

type rehearsalLogEntry struct {
	openObject
	Timestamp   time.Time                  `json:"timestamp"`
	InsertID    string                     `json:"insertId,omitempty"`
	Severity    string                     `json:"severity,omitempty"`
	Resource    *rehearsalLogResource      `json:"resource,omitempty"`
	JSONPayload map[string]json.RawMessage `json:"jsonPayload,omitempty"`
	TextPayload string                     `json:"textPayload,omitempty"`
}

type rehearsalLogResource struct {
	openObject
	Labels map[string]string `json:"labels"`
}

type rehearsalPolicies struct {
	openObject
	AlertPolicies []rehearsalPolicy `json:"alertPolicies"`
}

// A policy is read for its log conditions only: whether it was enabled, and where it notified, when
// the line was logged, is not what it says when the check reads it.
type rehearsalPolicy struct {
	openObject
	Name       string               `json:"name"`
	Conditions []rehearsalCondition `json:"conditions,omitempty"`
}

type rehearsalCondition struct {
	openObject
	MatchedLog *rehearsalMatchedLog `json:"conditionMatchedLog,omitempty"`
}

type rehearsalMatchedLog struct {
	openObject
	Filter string `json:"filter"`
}

// The alerts Cloud Monitoring opened, as alerts.list gives them: the policy that opened each, the
// resource of the log line that opened it, and the labels the policy extracted from that line; and
// when the check asked for them, which the live run adds.
type rehearsalAlerts struct {
	openObject
	Alerts []rehearsalAlert `json:"alerts"`
	ReadAt *time.Time       `json:"read_at,omitempty"`
}

type rehearsalAlert struct {
	openObject
	Name      string                 `json:"name"`
	OpenTime  time.Time              `json:"openTime"`
	CloseTime *time.Time             `json:"closeTime,omitempty"`
	Resource  rehearsalAlertResource `json:"resource"`
	Log       *rehearsalAlertLog     `json:"log,omitempty"`
	Policy    rehearsalAlertPolicy   `json:"policy"`
}

type rehearsalAlertResource struct {
	openObject
	Type   string            `json:"type"`
	Labels map[string]string `json:"labels"`
}

type rehearsalAlertLog struct {
	openObject
	ExtractedLabels map[string]string `json:"extractedLabels,omitempty"`
}

type rehearsalAlertPolicy struct {
	openObject
	Name string `json:"name"`
}

// rehearsalLine is one line of the bot's log, from its JSON form or slog's text form, with the
// labels of the resource that wrote it.
type rehearsalLine struct {
	at      time.Time
	level   string
	message string
	fields  map[string]string
	labels  map[string]string
	insert  string
}

var (
	slogTextLine  = regexp.MustCompile(`^time=(\S+) level=(\S+) msg=("(?:[^"\\]|\\.)*")(.*)$`)
	slogTextField = regexp.MustCompile(`^\s+([A-Za-z0-9_.]+)=("(?:[^"\\]|\\.)*"|\S*)`)
)

func (e rehearsalLogEntry) line() (rehearsalLine, error) {
	out := rehearsalLine{at: e.Timestamp, level: e.Severity, fields: map[string]string{}, labels: map[string]string{}, insert: e.InsertID}
	if e.Resource != nil {
		out.labels = e.Resource.Labels
	}
	unparsed := fmt.Errorf("the entry at %s (insertId %s) is neither the bot's JSON line nor slog's text line", utcText(e.Timestamp), e.InsertID)
	if e.JSONPayload != nil {
		for key, raw := range e.JSONPayload {
			var text string
			if json.Unmarshal(raw, &text) != nil {
				text = string(raw)
			}
			out.fields[key] = text
		}
		out.message = out.fields["message"]
		if out.message == "" {
			return out, unparsed
		}
		return out, nil
	}
	m := slogTextLine.FindStringSubmatch(strings.TrimRight(e.TextPayload, "\n"))
	if m == nil {
		return out, unparsed
	}
	message, err := strconv.Unquote(m[3])
	if err != nil {
		return out, unparsed
	}
	out.message, out.level = message, map[string]string{"WARN": "WARNING"}[m[2]]
	if out.level == "" {
		out.level = m[2]
	}
	for rest := m[4]; rest != ""; {
		f := slogTextField.FindStringSubmatch(rest)
		if f == nil {
			break
		}
		value := f[2]
		if unquoted, err := strconv.Unquote(value); err == nil {
			value = unquoted
		}
		out.fields[f[1]] = value
		rest = rest[len(f[0]):]
	}
	return out, nil
}

// rehearsalReads serves the record's reads, and lists each key a step asked for that the record
// lacks: the live run reads those keys next.
type rehearsalReads struct {
	record *rehearsalRecord
	wanted []string
	asked  map[string]bool
	cache  map[string]any
}

func (r *rehearsalReads) raw(key string) (json.RawMessage, error) {
	read, ok := r.record.Reads[key]
	switch {
	case !ok:
		if !r.asked[key] {
			r.asked[key] = true
			r.wanted = append(r.wanted, key)
		}
		return nil, fmt.Errorf("%s: not read", key)
	case read.Error != "":
		return nil, fmt.Errorf("%s: %s", key, read.Error)
	case len(read.Answer) == 0:
		return nil, fmt.Errorf("%s: the record holds neither an answer nor an error", key)
	}
	return read.Answer, nil
}

type rehearsalCached[T any] struct {
	value T
	err   error
}

// readAs decodes one read strictly, once.
func readAs[T any](r *rehearsalReads, key string) (T, error) {
	if c, ok := r.cache[key].(rehearsalCached[T]); ok {
		return c.value, c.err
	}
	var value T
	raw, err := r.raw(key)
	if err == nil {
		var g gaps
		value, g = decodeStrict[T](key, raw, false)
		if len(g) > 0 {
			err = gapError(g)
		}
	}
	if _, recorded := r.record.Reads[key]; recorded {
		r.cache[key] = rehearsalCached[T]{value: value, err: err}
	}
	return value, err
}

// readList decodes a list read as listPages, whole and row by row.
func readList[T any](r *rehearsalReads, key string) ([]T, error) {
	if c, ok := r.cache["rows of "+key].(rehearsalCached[[]T]); ok {
		return c.value, c.err
	}
	pages, err := readAs[listPages](r, key)
	if err != nil {
		return nil, err
	}
	rows, g := listRows[T](pages, false)
	if len(g) > 0 {
		err = gapError(g)
	}
	r.cache["rows of "+key] = rehearsalCached[[]T]{value: rows, err: err}
	return rows, err
}

// rehearsalView is the record as the steps read it.
type rehearsalView struct {
	reads        *rehearsalReads
	repo         string
	since, until time.Time
	days         []string
	log          rehearsalLogSource
}

func (v *rehearsalView) inWindow(t time.Time) bool {
	return !t.Before(v.since) && !t.After(v.until)
}

// dayRows reads one route on each of the days, reading every day before it reports an error, so a
// live run asks for all of them in one round. A row served on two days must be the same row.
func dayRows[T any, R any](v *rehearsalView, route string, days []string, rows func(T) []R, id func(R) string) ([]R, error) {
	var out []R
	byID := map[string]R{}
	var first error
	for _, day := range days {
		answer, err := readAs[T](v.reads, rehearsalDispatchKey(route, day))
		if err != nil {
			first = cmp.Or(first, err)
			continue
		}
		for _, row := range rows(answer) {
			key := id(row)
			if seen, ok := byID[key]; ok {
				if !reflect.DeepEqual(seen, row) {
					first = cmp.Or(first, fmt.Errorf("dispatch %s: %s differs between two days", route, key))
				}
				continue
			}
			byID[key] = row
			out = append(out, row)
		}
	}
	return out, first
}

// stagings lists the stagings whose time overlaps the window, in the order they started: Dispatch's
// staging route by the day each started, from the day before the window on, and by the day each
// ended, on the window's days. A staging served by both must be the same row. A staging that started
// before the day before the window and is still active, or ended after the window, is in neither
// list, so the check does not see it.
func (v *rehearsalView) stagings() ([]rehearsalStaging, error) {
	rows := func(a rehearsalStagings) []rehearsalStaging { return a.Stagings }
	id := func(s rehearsalStaging) string { return s.ID }
	started, startedErr := dayRows(v, "staging", rehearsalDays(v.since.AddDate(0, 0, -1), v.until), rows, id)
	ended, endedErr := dayRows(v, rehearsalStagingEnded, v.days, rows, id)
	if err := cmp.Or(startedErr, endedErr); err != nil {
		return nil, err
	}
	byID := map[string]rehearsalStaging{}
	var out []rehearsalStaging
	for _, s := range slices.Concat(started, ended) {
		if seen, ok := byID[s.ID]; ok {
			if !reflect.DeepEqual(seen, s) {
				return nil, fmt.Errorf("dispatch staging: %s differs between the list by start day and the list by end day", s.ID)
			}
			continue
		}
		byID[s.ID] = s
		if !s.StartedAt.After(v.until) && (s.EndedAt == nil || !s.EndedAt.Before(v.since)) {
			out = append(out, s)
		}
	}
	slices.SortStableFunc(out, func(a, b rehearsalStaging) int { return a.StartedAt.Compare(b.StartedAt) })
	return out, nil
}

func (v *rehearsalView) journal() ([]rehearsalEntry, error) {
	rows, err := dayRows(v, "journal", v.days, func(a rehearsalJournal) []rehearsalEntry { return a.Entries }, func(e rehearsalEntry) string { return strconv.FormatInt(e.ID, 10) })
	slices.SortFunc(rows, func(a, b rehearsalEntry) int { return cmp.Compare(a.ID, b.ID) })
	return rows, err
}

// unlisted lists the stagings that the journal or the bot's log names in the window and Dispatch's
// staging routes do not list: a staging that started before the day before the window and is still
// active, or ended after the window, is in neither list. A journal row names its staging where a
// time of it, or of a layer's merge, is in the window; a line of the window names one in its
// staging field.
func (v *rehearsalView) unlisted() ([]string, error) {
	stagings, err := v.stagings()
	if err != nil {
		return nil, err
	}
	listed := map[string]bool{}
	for _, st := range stagings {
		listed[st.ID] = true
	}
	named := map[string]bool{}
	journal, journalErr := v.journal()
	for _, e := range journal {
		times := []*time.Time{&e.IntendedAt, e.PostedAt, e.ConfirmedAt, e.RefusedAt}
		for _, layer := range e.Layers {
			times = append(times, layer.LandedAt)
		}
		if slices.ContainsFunc(times, func(t *time.Time) bool { return t != nil && v.inWindow(*t) }) {
			named[e.Staging] = true
		}
	}
	lines, linesErr := v.lines()
	for _, line := range lines {
		if id := line.fields["staging"]; id != "" && v.botLine(line) {
			named[id] = true
		}
	}
	var out []string
	for id := range named {
		if !listed[id] {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	if len(out) == 0 {
		if err := cmp.Or(journalErr, linesErr); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// groups reads the groups route from the day before the window on: a group selected just before
// the window starts can stage in it.
func (v *rehearsalView) groups() (map[string]rehearsalGroup, error) {
	days := rehearsalDays(v.since.AddDate(0, 0, -1), v.until)
	rows, err := dayRows(v, "groups", days, func(a rehearsalGroups) []rehearsalGroup { return a.Groups }, func(g rehearsalGroup) string { return g.ID })
	out := map[string]rehearsalGroup{}
	for _, g := range rows {
		out[g.ID] = g
	}
	return out, err
}

// landed lists the layers a journal row records GitHub merged in the window: each layer with its
// merge commit and GitHub's merge time (landed_at) in the window, in a receipt the bot confirmed, or
// in a failure row of a stack GitHub merged in part. A failure row that refuses a merge as outside
// the landing is no receipt, as the bot's givesMerges reads it. When the bot confirmed the receipt
// does not bound the merge. It also gives, by pull request, each layer whose merge is unknown: a
// confirmed receipt's layer that names no merge commit or no merge time, and a failure row's layer
// that names a merge commit and no merge time.
func (v *rehearsalView) landed(e rehearsalEntry) ([]rehearsalLayer, map[int]error) {
	confirmed := e.ConfirmedAt != nil && (e.Action == "success_posted" || e.Action == "found_done")
	if !confirmed && (e.Action != "failure_posted" || e.RefusedKind == refusedOutside) {
		return nil, nil
	}
	var out []rehearsalLayer
	unknown := map[int]error{}
	for _, layer := range e.Layers {
		switch {
		case layer.Commit == "" && confirmed:
			unknown[layer.Number] = fmt.Errorf("journal row %d's receipt of #%d names no merge commit", e.ID, layer.Number)
		case layer.Commit == "":
		case layer.LandedAt == nil:
			unknown[layer.Number] = fmt.Errorf("journal row %d names #%d's merge commit %s and no merge time", e.ID, layer.Number, layer.Commit)
		case v.inWindow(*layer.LandedAt):
			out = append(out, layer)
		}
	}
	return out, unknown
}

// refusedOutside is the refusal kind of a merge the bot refused as outside its landing.
const refusedOutside = "merged_outside_landing"

func (v *rehearsalView) pull(n int) (rehearsalPull, error) {
	p, err := readAs[rehearsalPull](v.reads, rehearsalPullKey(n))
	if err == nil && p.Number != n {
		err = fmt.Errorf("%s: GitHub answered for pull request %d", rehearsalPullKey(n), p.Number)
	}
	return p, err
}

// issueEvents lists the events of a pull request's issue, where GitHub records a change of its base
// branch.
func (v *rehearsalView) issueEvents(n int) ([]rehearsalIssueEvent, error) {
	return readList[rehearsalIssueEvent](v.reads, rehearsalIssueEventsKey(n))
}

// pullComments lists the comments on a pull request's conversation, each once.
func (v *rehearsalView) pullComments(n int) ([]rehearsalGitHubComment, error) {
	comments, err := readList[rehearsalGitHubComment](v.reads, rehearsalIssueCommentsKey(n))
	if err != nil {
		return nil, err
	}
	seen := map[int64]bool{}
	for _, c := range comments {
		if seen[c.ID] {
			return nil, fmt.Errorf("%s: holds comment %d twice", rehearsalIssueCommentsKey(n), c.ID)
		}
		seen[c.ID] = true
	}
	return comments, nil
}

var dispatchCommentLink = regexp.MustCompile(`^dispatch://([A-Za-z][A-Za-z0-9]*-\d+)/comment/([^/\s]+)$`)

// dispatchComments lists all of an issue's comments, each once.
func (v *rehearsalView) dispatchComments(issue string) ([]rehearsalDispatchComment, error) {
	key := rehearsalDispatchCommentsKey(issue)
	page, err := readAs[rehearsalDispatchComments](v.reads, key)
	switch {
	case err != nil:
		return nil, err
	case page.Items == nil:
		return nil, fmt.Errorf("%s: items is null", key)
	case len(*page.Items) != page.Total:
		return nil, fmt.Errorf("%s: holds %d comments of the %d Dispatch counts", key, len(*page.Items), page.Total)
	}
	seen := map[string]bool{}
	for _, c := range *page.Items {
		if seen[c.ID] {
			return nil, fmt.Errorf("%s: holds comment %s twice", key, c.ID)
		}
		seen[c.ID] = true
	}
	return *page.Items, nil
}

// departureComment finds the Dispatch comment a departure links, and names its issue.
func (v *rehearsalView) departureComment(l rehearsalLeft) (rehearsalDispatchComment, string, bool, error) {
	m := dispatchCommentLink.FindStringSubmatch(l.Comment)
	if m == nil {
		return rehearsalDispatchComment{}, "", false, fmt.Errorf("#%d's departure names comment %q, which is not a Dispatch comment link (dispatch://<issue>/comment/<id>)", l.Number, l.Comment)
	}
	comments, err := v.dispatchComments(m[1])
	if err != nil {
		return rehearsalDispatchComment{}, m[1], false, err
	}
	i := slices.IndexFunc(comments, func(c rehearsalDispatchComment) bool { return c.ID == m[2] })
	if i < 0 {
		return rehearsalDispatchComment{}, m[1], false, nil
	}
	return comments[i], m[1], true, nil
}

// departedAt bounds when a member left a staging. The bot logs the line that says a member leaves
// and then writes the departure, so the line's time is at or before it; the comment that tells the
// departure and the staging's end are written after it, so the earlier of them is at or after it.
// A stack layer leaves with the layer below it, in the same write, and the bot logs the line for
// the lowest layer that left. A bound the records do not give is zero.
func (v *rehearsalView) departedAt(st rehearsalStaging, l rehearsalLeft) (from, by time.Time) {
	lowest := l
	for range st.Left {
		below, err := strconv.Atoi(strings.TrimPrefix(lowest.Test, "#"))
		if lowest.Reason != "layer_below_left" || !strings.HasPrefix(lowest.Test, "#") || err != nil {
			break
		}
		lower, ok := departure(st, below)
		if !ok {
			break
		}
		lowest = lower
	}
	if lines, err := v.lines(); err == nil {
		for _, line := range lines {
			if line.message == rehearsalLeaves && v.botLine(line) && line.fields["staging"] == st.ID && line.fields["number"] == strconv.Itoa(lowest.Number) {
				from = line.at
				break
			}
		}
	}
	if st.EndedAt != nil {
		by = *st.EndedAt
	}
	if l.Comment != "" {
		if c, _, found, err := v.departureComment(l); err == nil && found && (by.IsZero() || c.CreatedAt.Before(by)) {
			by = c.CreatedAt
		}
	}
	return from, by
}

// departedText names the bounds of a departure.
func departedText(from, by time.Time) string {
	switch {
	case from.IsZero() && by.IsZero():
		return "at a time no record gives"
	case from.IsZero():
		return "by " + utcText(by)
	case by.IsZero():
		return "from " + utcText(from) + " on"
	}
	return "between " + utcText(from) + " and " + utcText(by)
}

func (v *rehearsalView) commit(sha string) (rehearsalCommit, error) {
	c, err := readAs[rehearsalCommit](v.reads, rehearsalCommitKey(sha))
	if err == nil && c.SHA != sha {
		err = fmt.Errorf("%s: GitHub answered for commit %s", rehearsalCommitKey(sha), c.SHA)
	}
	return c, err
}

// treeEntry is what a tree holds at a path.
type treeEntry struct{ mode, kind, sha string }

func (v *rehearsalView) treeFiles(sha string) (map[string]treeEntry, error) {
	key := rehearsalTreeKey(sha)
	t, err := readAs[rehearsalTree](v.reads, key)
	switch {
	case err != nil:
		return nil, err
	case t.SHA != sha:
		return nil, fmt.Errorf("%s: GitHub answered for tree %s", key, t.SHA)
	case t.Truncated:
		return nil, fmt.Errorf("%s: GitHub truncated the tree, so it may be partial", key)
	}
	out := map[string]treeEntry{}
	seen := map[string]bool{}
	for _, e := range t.Tree {
		if seen[e.Path] {
			return nil, fmt.Errorf("%s: holds %s twice", key, e.Path)
		}
		seen[e.Path] = true
		if e.Type != "tree" {
			out[e.Path] = treeEntry{mode: e.Mode, kind: e.Type, sha: e.SHA}
		}
	}
	return out, nil
}

// holdsFile reports whether a commit's tree holds a file at a path.
func (v *rehearsalView) holdsFile(commit, path string) (bool, error) {
	c, err := v.commit(commit)
	if err != nil {
		return false, err
	}
	files, err := v.treeFiles(c.Tree.SHA)
	if err != nil {
		return false, err
	}
	e, ok := files[path]
	return ok && e.kind == "blob", nil
}

// onDefaultBranch reports whether a commit is on the repository's default branch: GitHub compares
// the commit with the branch as the branch ahead of it, or the same.
func (v *rehearsalView) onDefaultBranch(commit string) (bool, string, error) {
	repo, err := readAs[rehearsalRepository](v.reads, rehearsalRepoKey)
	if err != nil {
		return false, "", err
	}
	if repo.DefaultBranch == "" {
		return false, "", fmt.Errorf("%s: names no default branch", rehearsalRepoKey)
	}
	c, err := readAs[rehearsalCompare](v.reads, rehearsalCompareKey(commit, repo.DefaultBranch))
	if err != nil {
		return false, "", err
	}
	if (c.Status == "ahead" || c.Status == "identical") && c.BehindBy == 0 {
		return true, "", nil
	}
	return false, fmt.Sprintf("is not on %s: GitHub compares it with %s as %s, %d behind", repo.DefaultBranch, repo.DefaultBranch, c.Status, c.BehindBy), nil
}

func (v *rehearsalView) run(id int64) (rehearsalRun, error) {
	run, err := readAs[rehearsalRun](v.reads, rehearsalRunKey(id))
	if err == nil && run.ID != id {
		err = fmt.Errorf("%s: GitHub answered for run %d", rehearsalRunKey(id), run.ID)
	}
	return run, err
}

func (v *rehearsalView) attempt(id int64, attempt int) (rehearsalRun, error) {
	key := rehearsalAttemptKey(id, attempt)
	run, err := readAs[rehearsalRun](v.reads, key)
	if err == nil && (run.ID != id || run.RunAttempt != attempt) {
		err = fmt.Errorf("%s: GitHub answered for run %d attempt %d", key, run.ID, run.RunAttempt)
	}
	return run, err
}

func (v *rehearsalView) jobs(id int64, attempt int) ([]rehearsalJob, error) {
	return readList[rehearsalJob](v.reads, rehearsalJobsKey(id, attempt))
}

// lines lists the bot's lines in the window, in time order: the lines of other repositories are
// left out, and "dispatch: starting", which names none, is kept. An entry the check cannot read
// makes the whole log unread, since it could be the line a step looks for.
func (v *rehearsalView) lines() ([]rehearsalLine, error) {
	log, err := readAs[rehearsalLog](v.reads, rehearsalLogKey)
	if err != nil {
		return nil, err
	}
	var out []rehearsalLine
	for _, entry := range log.Entries {
		line, err := entry.line()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", rehearsalLogKey, err)
		}
		if !v.inWindow(line.at) {
			continue
		}
		if repo, named := line.fields["repo"]; named && repo != v.repo {
			continue
		}
		out = append(out, line)
	}
	slices.SortStableFunc(out, func(a, b rehearsalLine) int { return a.at.Compare(b.at) })
	return out, nil
}

// botLine reports whether a line came from the bot's Dispatch container, which the record names.
func (v *rehearsalView) botLine(l rehearsalLine) bool {
	return l.labels["cluster_name"] == v.log.Cluster && l.labels["namespace_name"] == v.log.Namespace && l.labels["container_name"] == v.log.Container
}

// rehearsalPage is what Cloud Monitoring did with a line that pages: the alert it opened for the
// line, with why Cloud Monitoring logged that the alert's notification failed where it did; or why
// the line has no page.
type rehearsalPage struct {
	alert  string
	opened time.Time
	failed string
	none   string
}

// page finds the page of a line of the bot's log that pages: an alert Cloud Monitoring opened from
// the line's pod of the bot's container in the pageWait after the line, with the labels its policy
// extracts from the line naming value, of a policy whose log condition is the production filter of
// the line's resource, level and message. Cloud Monitoring logs a delivery only when it fails, and
// may retry it later: a failed delivery is given with its alert. The policies are read as they are
// when the check reads them: whether a policy was enabled when the line was logged, and where it
// notified, is in no record the check reads, so neither is judged. Unknown are: whether an alert of
// a policy that no longer matches the line, or that no longer exists, is the line's page; whether
// the line's pod opened an alert that names no pod; whether an alert that opened past the pageWait
// is the line's page; which line opened an alert when another line of the same pod, level, message
// and value came in the pageWait before the alert opened, or when that pageWait reaches outside the
// window, whose lines the check does not read; and whether an alert opened for the line when Cloud
// Monitoring's alerts were read before the pageWait after it ended.
func (v *rehearsalView) page(line rehearsalLine, labels []string, value string) (rehearsalPage, error) {
	policies, policiesErr := readAs[rehearsalPolicies](v.reads, rehearsalPoliciesKey)
	alerts, alertsErr := readAs[rehearsalAlerts](v.reads, rehearsalAlertsKey)
	deliveries, deliveriesErr := readAs[rehearsalLog](v.reads, rehearsalDeliveriesKey)
	lines, linesErr := v.lines()
	if err := cmp.Or(policiesErr, alertsErr, deliveriesErr, linesErr); err != nil {
		return rehearsalPage{}, err
	}
	known, matching := map[string]bool{}, map[string]bool{}
	var names []string
	for _, policy := range policies.AlertPolicies {
		named, matches := policy.matches(line)
		known[policy.Name] = !named || matches
		if matches {
			matching[policy.Name] = true
		}
	}
	for name := range matching {
		names = append(names, name)
	}
	slices.Sort(names)
	failed := map[string]string{}
	for _, e := range deliveries.Entries {
		var incident, summary string
		if !slices.Contains([]string{"WARNING", "ERROR", "CRITICAL", "ALERT", "EMERGENCY"}, e.Severity) || json.Unmarshal(e.JSONPayload["incident_id"], &incident) != nil {
			continue
		}
		_ = json.Unmarshal(e.JSONPayload["summary"], &summary)
		failed[incident] = cmp.Or(summary, e.Severity)
	}
	// The line's field that the policy's labels extract: repo_json and repo_text read repo.
	field, _, _ := strings.Cut(labels[0], "_")
	pod := line.labels["pod_name"]
	until := line.at.Add(pageWait)
	var undelivered *rehearsalPage
	var unsure, open []string
	// Another line of the pod, message and value in the pageWait before an alert opened could have
	// opened it; the check reads the bot's lines in the window only.
	otherLine := func(a rehearsalAlert) (rehearsalLine, bool, bool) {
		if a.OpenTime.Add(-pageWait).Before(v.since) || a.OpenTime.After(v.until) {
			return rehearsalLine{}, false, false
		}
		i := slices.IndexFunc(lines, func(l rehearsalLine) bool {
			return l.message == line.message && l.level == line.level && v.botLine(l) && l.labels["pod_name"] == pod && l.fields[field] == value &&
				!l.at.Before(a.OpenTime.Add(-pageWait)) && !l.at.After(a.OpenTime) && (l.insert != line.insert || !l.at.Equal(line.at))
		})
		if i < 0 {
			return rehearsalLine{}, false, true
		}
		return lines[i], true, true
	}
	for _, a := range alerts.Alerts {
		if a.Resource.Type != "k8s_container" || a.Resource.Labels["project_id"] != v.log.Project || a.Resource.Labels["cluster_name"] != v.log.Cluster ||
			a.Resource.Labels["namespace_name"] != v.log.Namespace || a.Resource.Labels["container_name"] != v.log.Container || a.Log == nil ||
			!slices.ContainsFunc(labels, func(label string) bool { return a.Log.ExtractedLabels[label] == value }) {
			continue
		}
		alertPod := a.Resource.Labels["pod_name"]
		if alertPod != "" && alertPod != pod {
			continue
		}
		id := a.Name[strings.LastIndex(a.Name, "/")+1:]
		opened := !a.OpenTime.Before(line.at) && !a.OpenTime.After(until)
		late := a.OpenTime.After(until)
		switch {
		case (opened || late) && matching[a.Policy.Name] && alertPod == "":
			unsure = append(unsure, fmt.Sprintf("alert %s of policy %s opened at %s for %s and names no pod, so whether the line's pod %s opened it is unknown",
				id, a.Policy.Name, utcText(a.OpenTime), value, pod))
		case opened && matching[a.Policy.Name]:
			other, found, read := otherLine(a)
			why, notDelivered := failed[id]
			switch {
			case !read:
				unsure = append(unsure, fmt.Sprintf("alert %s opened at %s from pod %s, and the bot's lines from %s to %s, which could have opened it, are partly outside the window the check reads, so which line opened it is unknown",
					id, utcText(a.OpenTime), pod, utcText(a.OpenTime.Add(-pageWait)), utcText(a.OpenTime)))
			case found:
				unsure = append(unsure, fmt.Sprintf("alert %s opened at %s from pod %s, and besides the line at %s, the bot's line at %s from that pod, with the same message and %s, came in the %s before it, so which line opened it is unknown",
					id, utcText(a.OpenTime), pod, utcText(line.at), utcText(other.at), field, pageWait))
			case !notDelivered:
				return rehearsalPage{alert: id, opened: a.OpenTime}, nil
			case undelivered == nil:
				undelivered = &rehearsalPage{alert: id, opened: a.OpenTime, failed: why}
			}
		case late && matching[a.Policy.Name]:
			if _, found, read := otherLine(a); !found || !read {
				unsure = append(unsure, fmt.Sprintf("alert %s of policy %s opened at %s from the line's pod for %s, %s after the line, past the %s the check allows a page, so whether it is the line's page is unknown",
					id, a.Policy.Name, utcText(a.OpenTime), value, a.OpenTime.Sub(line.at), pageWait))
			}
		case opened && !known[a.Policy.Name]:
			unsure = append(unsure, fmt.Sprintf("alert %s of policy %s opened at %s, from the line's pod for %s, and the policy's condition does not match the line now, or the policy no longer exists, so whether it is the line's page is unknown",
				id, a.Policy.Name, utcText(a.OpenTime), value))
		case matching[a.Policy.Name] && a.OpenTime.Before(line.at) && (a.CloseTime == nil || a.CloseTime.After(line.at)):
			open = append(open, fmt.Sprintf("; alert %s, which opened at %s before the line, was open, and Cloud Monitoring does not page again for a line of an open alert", id, utcText(a.OpenTime)))
		}
	}
	switch {
	case len(unsure) > 0:
		return rehearsalPage{}, errors.New(unsure[0])
	case undelivered != nil:
		return *undelivered, nil
	case len(names) == 0:
		return rehearsalPage{none: fmt.Sprintf("no alert policy's log condition is the production filter of %q from the bot's container", line.message)}, nil
	case alerts.ReadAt == nil:
		return rehearsalPage{}, fmt.Errorf("%s names no time the alerts were read at, so whether an alert opened for the line by %s is unknown", rehearsalAlertsKey, utcText(until))
	case alerts.ReadAt.Before(until):
		return rehearsalPage{}, fmt.Errorf("the alerts of Cloud Monitoring were read at %s, before %s, when an alert for the line at %s could still open, so whether one opened is unknown",
			utcText(*alerts.ReadAt), utcText(until), utcText(line.at))
	}
	return rehearsalPage{none: fmt.Sprintf("Cloud Monitoring opened no alert of %s from the line's pod %s for it from %s to %s%s",
		strings.Join(names, ", "), pod, utcText(line.at), utcText(until), strings.Join(open, ""))}, nil
}

// productionFilter is the log condition of the alert policies that page the bot's lines, as
// agent-infra's monitoring writes it, for a line's resource, level and message.
func productionFilter(line rehearsalLine) string {
	text := map[string]string{"WARNING": "WARN"}[line.level]
	if text == "" {
		text = line.level
	}
	return `resource.type="k8s_container" AND resource.labels.project_id="` + line.labels["project_id"] + `" AND resource.labels.cluster_name="` +
		line.labels["cluster_name"] + `" AND resource.labels.namespace_name="` + line.labels["namespace_name"] + `" AND resource.labels.container_name="` +
		line.labels["container_name"] + `" AND (textPayload=~"^time=[^ ]+ level=` + text + ` msg=\"` + line.message + `\" " OR (severity="` +
		line.level + `" AND jsonPayload.message="` + line.message + `"))`
}

// matches reports whether a policy's log condition names a line's message, and whether it matches
// the line: the condition is the production filter of the line's resource, level and message. A
// condition that differs from it in any clause (another resource label, another clause, a negation)
// may or may not select the line, so it names the line and does not match it.
func (p rehearsalPolicy) matches(line rehearsalLine) (names, matches bool) {
	want := productionFilter(line)
	for _, condition := range p.Conditions {
		if condition.MatchedLog == nil {
			continue
		}
		filter := strings.TrimSpace(condition.MatchedLog.Filter)
		if filter == want {
			return true, true
		}
		if strings.Contains(filter, line.message) {
			names = true
		}
	}
	return names, false
}
