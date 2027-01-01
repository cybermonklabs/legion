package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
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

// A pull request's files, with the head GitHub listed them at.
type rehearsalPullFiles struct {
	openObject
	HeadSHA string    `json:"head_sha"`
	Files   listPages `json:"files"`
}

type rehearsalFileChange struct {
	openObject
	Filename string `json:"filename"`
	Status   string `json:"status"`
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

type rehearsalPolicy struct {
	openObject
	Name                 string               `json:"name"`
	Enabled              *bool                `json:"enabled,omitempty"`
	Conditions           []rehearsalCondition `json:"conditions,omitempty"`
	NotificationChannels []string             `json:"notificationChannels,omitempty"`
}

type rehearsalCondition struct {
	openObject
	MatchedLog *rehearsalMatchedLog `json:"conditionMatchedLog,omitempty"`
}

type rehearsalMatchedLog struct {
	openObject
	Filter string `json:"filter"`
}

type rehearsalChannels struct {
	openObject
	NotificationChannels []rehearsalChannel `json:"notificationChannels"`
}

// A notification channel forwards a page unless it says enabled is false.
type rehearsalChannel struct {
	openObject
	Name    string `json:"name"`
	Enabled *bool  `json:"enabled,omitempty"`
}

// The alerts Cloud Monitoring opened, as alerts.list gives them: the policy that opened each, the
// resource of the log line that opened it, and the labels the policy extracted from that line.
type rehearsalAlerts struct {
	openObject
	Alerts []rehearsalAlert `json:"alerts"`
}

type rehearsalAlert struct {
	openObject
	Name     string                 `json:"name"`
	OpenTime time.Time              `json:"openTime"`
	Resource rehearsalAlertResource `json:"resource"`
	Log      *rehearsalAlertLog     `json:"log,omitempty"`
	Policy   rehearsalAlertPolicy   `json:"policy"`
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
}

var (
	slogTextLine  = regexp.MustCompile(`^time=(\S+) level=(\S+) msg=("(?:[^"\\]|\\.)*")(.*)$`)
	slogTextField = regexp.MustCompile(`^\s+([A-Za-z0-9_.]+)=("(?:[^"\\]|\\.)*"|\S*)`)
)

func (e rehearsalLogEntry) line() (rehearsalLine, error) {
	out := rehearsalLine{at: e.Timestamp, level: e.Severity, fields: map[string]string{}, labels: map[string]string{}}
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

// stagings lists the stagings that started in the window, in the order they started.
func (v *rehearsalView) stagings() ([]rehearsalStaging, error) {
	all, err := dayRows(v, "staging", v.days, func(a rehearsalStagings) []rehearsalStaging { return a.Stagings }, func(s rehearsalStaging) string { return s.ID })
	if err != nil {
		return nil, err
	}
	var out []rehearsalStaging
	for _, s := range all {
		if v.inWindow(s.StartedAt) {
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
// in a failure row of a stack GitHub merged in part. When the bot confirmed the receipt does not
// bound the merge. A confirmed receipt whose layer names no commit or merge time is unknown.
func (v *rehearsalView) landed(e rehearsalEntry) ([]rehearsalLayer, error) {
	confirmed := e.ConfirmedAt != nil && (e.Action == "success_posted" || e.Action == "found_done")
	if !confirmed && e.Action != "failure_posted" {
		return nil, nil
	}
	var out []rehearsalLayer
	for _, layer := range e.Layers {
		if layer.Commit == "" || layer.LandedAt == nil {
			if confirmed {
				return nil, fmt.Errorf("journal row %d's receipt of #%d names no merge commit or no merge time", e.ID, layer.Number)
			}
			continue
		}
		if v.inWindow(*layer.LandedAt) {
			out = append(out, layer)
		}
	}
	return out, nil
}

func (v *rehearsalView) pull(n int) (rehearsalPull, error) {
	return readAs[rehearsalPull](v.reads, rehearsalPullKey(n))
}

// githubPullFilesLimit is the number of files GitHub lists for a pull request at most.
const githubPullFilesLimit = 3000

// files lists a pull request's files, and the head GitHub listed them at.
func (v *rehearsalView) files(n int) ([]rehearsalFileChange, string, error) {
	key := rehearsalFilesKey(n)
	read, err := readAs[rehearsalPullFiles](v.reads, key)
	if err != nil {
		return nil, "", err
	}
	if read.HeadSHA == "" {
		return nil, "", fmt.Errorf("%s: names no head the files were listed at", key)
	}
	files, g := listRows[rehearsalFileChange](read.Files, false)
	switch {
	case len(g) > 0:
		return nil, "", gapError(g.from(key))
	case len(files) >= githubPullFilesLimit:
		return nil, "", fmt.Errorf("%s: lists %d files, GitHub's limit, so the list may be partial", key, len(files))
	}
	return files, read.HeadSHA, nil
}

var dispatchCommentLink = regexp.MustCompile(`^dispatch://([A-Za-z][A-Za-z0-9]*-\d+)/comment/([^/\s]+)$`)

// dispatchComments lists all of an issue's comments.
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

// departedAt is when a member left a staging: the time of the bot's line that says it leaves,
// exact, or where the log holds no such line, the time of the comment that tells it or the staging's
// end, each written after the departure, so each only bounds it. A stack layer leaves with the layer
// below it, in the same write, and the bot logs the line for the lowest layer that left.
func (v *rehearsalView) departedAt(st rehearsalStaging, l rehearsalLeft) (time.Time, bool, error) {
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
				return line.at, true, nil
			}
		}
	}
	if l.Comment != "" {
		c, issue, found, err := v.departureComment(l)
		switch {
		case err != nil:
			return time.Time{}, false, err
		case !found:
			return time.Time{}, false, fmt.Errorf("#%d's departure from staging %s names comment %s, which Dispatch's issue %s does not hold, so its time is unknown", l.Number, st.ID, l.Comment, issue)
		}
		return c.CreatedAt, false, nil
	}
	if st.EndedAt != nil {
		return *st.EndedAt, false, nil
	}
	return time.Time{}, false, fmt.Errorf("#%d's departure from staging %s tells no comment, and the staging has not ended, so its time is unknown", l.Number, st.ID)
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

// treeFiles reads a tree recursively, and keeps what it holds at each path but its directories,
// whose objects change with what they hold.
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
	for _, e := range t.Tree {
		if e.Type != "tree" {
			out[e.Path] = treeEntry{mode: e.Mode, kind: e.Type, sha: e.SHA}
		}
	}
	return out, nil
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

// rehearsalPage is what Cloud Monitoring did with a line that pages: the alert that paged, or why
// the line has no page.
type rehearsalPage struct {
	alert  string
	opened time.Time
	none   string
}

// page finds the page of a log line of this level and message: an alert that an enabled policy
// matching the line opened from the bot's container, with the labels the policy extracts from the
// line naming this line's value, at a time from..to, whose notification Cloud Monitoring did not log
// as failed. The policy needs an enabled notification channel. Cloud Monitoring logs a delivery
// only when it fails, so an alert with no such entry counts as delivered.
func (v *rehearsalView) page(level, message string, labels []string, value string, from, to time.Time) (rehearsalPage, error) {
	policies, err := readAs[rehearsalPolicies](v.reads, rehearsalPoliciesKey)
	if err != nil {
		return rehearsalPage{}, err
	}
	matched := map[string]bool{}
	var unknown error
	for _, policy := range policies.AlertPolicies {
		if !policy.matches(level, message) {
			continue
		}
		switch {
		case policy.Enabled == nil:
			unknown = fmt.Errorf("%s: %s does not say whether it is enabled", rehearsalPoliciesKey, policy.Name)
			continue
		case !*policy.Enabled:
			continue
		}
		delivers, err := v.channelsDeliver(policy.NotificationChannels)
		switch {
		case err != nil:
			unknown = err
		case delivers:
			matched[policy.Name] = true
		}
	}
	if len(matched) == 0 {
		if unknown != nil {
			return rehearsalPage{}, unknown
		}
		return rehearsalPage{none: fmt.Sprintf("no enabled alert policy with an enabled notification channel matches %q", message)}, nil
	}
	alerts, alertsErr := readAs[rehearsalAlerts](v.reads, rehearsalAlertsKey)
	deliveries, deliveriesErr := readAs[rehearsalLog](v.reads, rehearsalDeliveriesKey)
	if err := cmp.Or(alertsErr, deliveriesErr); err != nil {
		return rehearsalPage{}, err
	}
	failed := map[string]string{}
	for _, e := range deliveries.Entries {
		var incident, summary string
		if !slices.Contains([]string{"WARNING", "ERROR", "CRITICAL", "ALERT", "EMERGENCY"}, e.Severity) || json.Unmarshal(e.JSONPayload["incident_id"], &incident) != nil {
			continue
		}
		_ = json.Unmarshal(e.JSONPayload["summary"], &summary)
		failed[incident] = cmp.Or(summary, e.Severity)
	}
	var undelivered []string
	for _, a := range alerts.Alerts {
		if !matched[a.Policy.Name] || a.Resource.Type != "k8s_container" || a.Resource.Labels["project_id"] != v.log.Project ||
			a.Resource.Labels["cluster_name"] != v.log.Cluster || a.Resource.Labels["namespace_name"] != v.log.Namespace ||
			a.Resource.Labels["container_name"] != v.log.Container || a.OpenTime.Before(from) || a.OpenTime.After(to) || a.Log == nil ||
			!slices.ContainsFunc(labels, func(label string) bool { return a.Log.ExtractedLabels[label] == value }) {
			continue
		}
		id := a.Name[strings.LastIndex(a.Name, "/")+1:]
		if why, ok := failed[id]; ok {
			undelivered = append(undelivered, fmt.Sprintf("alert %s opened at %s, and Cloud Monitoring logged that its notification failed: %s", id, utcText(a.OpenTime), why))
			continue
		}
		return rehearsalPage{alert: id, opened: a.OpenTime}, nil
	}
	if len(undelivered) > 0 {
		return rehearsalPage{none: strings.Join(undelivered, "; ")}, nil
	}
	return rehearsalPage{none: fmt.Sprintf("Cloud Monitoring opened no alert of %s from the bot's container for it from %s to %s",
		strings.Join(slices.Sorted(maps.Keys(matched)), ", "), utcText(from), utcText(to))}, nil
}

// matches reports whether a policy's log condition names a line of this level and message, in the
// bot's JSON form or slog's text form.
func (p rehearsalPolicy) matches(level, message string) bool {
	text := map[string]string{"WARNING": "WARN"}[level]
	if text == "" {
		text = level
	}
	for _, condition := range p.Conditions {
		if condition.MatchedLog == nil {
			continue
		}
		filter := condition.MatchedLog.Filter
		if strings.Contains(filter, fmt.Sprintf("jsonPayload.message=%q", message)) && strings.Contains(filter, fmt.Sprintf("severity=%q", level)) ||
			strings.Contains(filter, fmt.Sprintf(`level=%s msg=\"%s\"`, text, message)) {
			return true
		}
	}
	return false
}

// channelsDeliver reports whether a policy's notification channels can page: one of them exists
// and is enabled.
func (v *rehearsalView) channelsDeliver(names []string) (bool, error) {
	if len(names) == 0 {
		return false, nil
	}
	channels, err := readAs[rehearsalChannels](v.reads, rehearsalChannelsKey)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(channels.NotificationChannels, func(c rehearsalChannel) bool {
		return slices.Contains(names, c.Name) && (c.Enabled == nil || *c.Enabled)
	}), nil
}
