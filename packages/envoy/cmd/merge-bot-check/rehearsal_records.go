package main

import (
	"cmp"
	"encoding/json"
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
	Members   []rehearsalMember `json:"members"`
	Pushes    []rehearsalPush   `json:"pushes"`
	Left      []rehearsalLeft   `json:"left"`
}

type rehearsalMember struct {
	openObject
	Number int    `json:"number"`
	Head   string `json:"head"`
}

// A push's attempt and reruns are t-second-run's record of a run's attempts, which Dispatch serves
// with attempts=true. No published schema holds them yet.
type rehearsalPush struct {
	openObject
	N          int                `json:"n"`
	Run        int64              `json:"run"`
	IntendedAt time.Time          `json:"intended_at"`
	Attempt    *int               `json:"attempt,omitempty"`
	Reruns     *[]rehearsalReruns `json:"reruns,omitempty"`
}

type rehearsalReruns struct {
	openObject
	Run      int64              `json:"run"`
	Attempts []rehearsalAttempt `json:"attempts"`
}

type rehearsalAttempt struct {
	openObject
	Attempt    int       `json:"attempt"`
	Commit     string    `json:"commit"`
	RecordedAt time.Time `json:"recorded_at"`
}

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
	Number int    `json:"number"`
	Head   string `json:"head"`
	Commit string `json:"commit"`
}

type rehearsalGroups struct {
	openObject
	Groups []rehearsalGroup `json:"groups"`
}

type rehearsalGroup struct {
	openObject
	ID   string `json:"id"`
	Mode string `json:"mode"`
}

type rehearsalPull struct {
	openObject
	Number         int           `json:"number"`
	Merged         bool          `json:"merged"`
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

type rehearsalFileChange struct {
	openObject
	Filename         string  `json:"filename"`
	Status           string  `json:"status"`
	SHA              *string `json:"sha"`
	PreviousFilename string  `json:"previous_filename,omitempty"`
}

type rehearsalComment struct {
	openObject
	ID      int64         `json:"id"`
	HTMLURL string        `json:"html_url"`
	User    rehearsalUser `json:"user"`
}

type rehearsalUser struct {
	openObject
	Login string `json:"login"`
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

type rehearsalCompare struct {
	openObject
	Files []rehearsalFileChange `json:"files"`
}

type rehearsalRun struct {
	openObject
	ID           int64     `json:"id"`
	RunAttempt   int       `json:"run_attempt"`
	HeadSHA      string    `json:"head_sha"`
	Conclusion   *string   `json:"conclusion"`
	RunStartedAt time.Time `json:"run_started_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

type rehearsalLog struct {
	openObject
	Entries []rehearsalLogEntry `json:"entries"`
}

type rehearsalLogEntry struct {
	openObject
	Timestamp   time.Time                  `json:"timestamp"`
	Severity    string                     `json:"severity,omitempty"`
	JSONPayload map[string]json.RawMessage `json:"jsonPayload,omitempty"`
	TextPayload string                     `json:"textPayload,omitempty"`
}

type rehearsalPolicies struct {
	openObject
	AlertPolicies []rehearsalPolicy `json:"alertPolicies"`
}

type rehearsalPolicy struct {
	openObject
	Name       string               `json:"name"`
	Enabled    *bool                `json:"enabled,omitempty"`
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

// rehearsalLine is one line of the bot's log, from its JSON form or slog's text form.
type rehearsalLine struct {
	at      time.Time
	level   string
	message string
	fields  map[string]string
}

var (
	slogTextLine  = regexp.MustCompile(`^time=(\S+) level=(\S+) msg=("(?:[^"\\]|\\.)*")(.*)$`)
	slogTextField = regexp.MustCompile(`^\s+([A-Za-z0-9_.]+)=("(?:[^"\\]|\\.)*"|\S*)`)
)

func (e rehearsalLogEntry) line() (rehearsalLine, bool) {
	out := rehearsalLine{at: e.Timestamp, level: e.Severity, fields: map[string]string{}}
	if e.JSONPayload != nil {
		for key, raw := range e.JSONPayload {
			var text string
			if json.Unmarshal(raw, &text) != nil {
				text = string(raw)
			}
			out.fields[key] = text
		}
		out.message = out.fields["message"]
		return out, out.message != ""
	}
	m := slogTextLine.FindStringSubmatch(strings.TrimRight(e.TextPayload, "\n"))
	if m == nil {
		return out, false
	}
	message, err := strconv.Unquote(m[3])
	if err != nil {
		return out, false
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
	return out, true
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
}

func (v *rehearsalView) inWindow(t time.Time) bool {
	return !t.Before(v.since) && !t.After(v.until)
}

// dayRows reads one route on each day of the window, reading every day before it reports an error,
// so a live run asks for all of them in one round. A row served on two days must be the same row.
func dayRows[T any, R any](v *rehearsalView, route string, rows func(T) []R, id func(R) string) ([]R, error) {
	var out []R
	byID := map[string]R{}
	var first error
	for _, day := range v.days {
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
	return v.stagingsOf("staging")
}

// attemptStagings is the staging route with attempts=true, which serves t-second-run's record.
func (v *rehearsalView) attemptStagings() ([]rehearsalStaging, error) {
	return v.stagingsOf("staging attempts")
}

func (v *rehearsalView) stagingsOf(route string) ([]rehearsalStaging, error) {
	all, err := dayRows(v, route, func(a rehearsalStagings) []rehearsalStaging { return a.Stagings }, func(s rehearsalStaging) string { return s.ID })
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
	rows, err := dayRows(v, "journal", func(a rehearsalJournal) []rehearsalEntry { return a.Entries }, func(e rehearsalEntry) string { return strconv.FormatInt(e.ID, 10) })
	slices.SortFunc(rows, func(a, b rehearsalEntry) int { return cmp.Compare(a.ID, b.ID) })
	return rows, err
}

func (v *rehearsalView) groups() (map[string]rehearsalGroup, error) {
	rows, err := dayRows(v, "groups", func(a rehearsalGroups) []rehearsalGroup { return a.Groups }, func(g rehearsalGroup) string { return g.ID })
	out := map[string]rehearsalGroup{}
	for _, g := range rows {
		out[g.ID] = g
	}
	return out, err
}

func (v *rehearsalView) pull(n int) (rehearsalPull, error) {
	return readAs[rehearsalPull](v.reads, rehearsalPullKey(n))
}

func (v *rehearsalView) files(n int) ([]rehearsalFileChange, error) {
	return readList[rehearsalFileChange](v.reads, rehearsalFilesKey(n))
}

func (v *rehearsalView) comments(n int) ([]rehearsalComment, error) {
	return readList[rehearsalComment](v.reads, rehearsalCommentsKey(n))
}

func (v *rehearsalView) commit(sha string) (rehearsalCommit, error) {
	c, err := readAs[rehearsalCommit](v.reads, rehearsalCommitKey(sha))
	if err == nil && c.SHA != sha {
		err = fmt.Errorf("%s: GitHub answered for commit %s", rehearsalCommitKey(sha), c.SHA)
	}
	return c, err
}

// githubCompareLimit is the number of files GitHub's compare lists at most.
const githubCompareLimit = 300

func (v *rehearsalView) compare(base, head string) ([]rehearsalFileChange, error) {
	key := rehearsalCompareKey(base, head)
	c, err := readAs[rehearsalCompare](v.reads, key)
	if err == nil && len(c.Files) >= githubCompareLimit {
		err = fmt.Errorf("%s: lists %d files, GitHub's limit, so the list may be partial", key, len(c.Files))
	}
	return c.Files, err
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

// lines lists the bot's lines in the window, in time order: the lines of other repositories are
// left out, and "dispatch: starting", which names none, is kept.
func (v *rehearsalView) lines() ([]rehearsalLine, error) {
	log, err := readAs[rehearsalLog](v.reads, rehearsalLogKey)
	if err != nil {
		return nil, err
	}
	var out []rehearsalLine
	for _, entry := range log.Entries {
		line, ok := entry.line()
		if !ok || !v.inWindow(line.at) {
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

// pages reports whether an enabled alert policy pages a log line of this level and message.
func (v *rehearsalView) pages(level, message string) (bool, error) {
	policies, err := readAs[rehearsalPolicies](v.reads, rehearsalPoliciesKey)
	if err != nil {
		return false, err
	}
	text := map[string]string{"WARNING": "WARN"}[level]
	if text == "" {
		text = level
	}
	var unknown error
	for _, policy := range policies.AlertPolicies {
		for _, condition := range policy.Conditions {
			if condition.MatchedLog == nil {
				continue
			}
			filter := condition.MatchedLog.Filter
			jsonForm := strings.Contains(filter, fmt.Sprintf("jsonPayload.message=%q", message)) && strings.Contains(filter, fmt.Sprintf("severity=%q", level))
			textForm := strings.Contains(filter, fmt.Sprintf(`level=%s msg=\"%s\"`, text, message))
			if !jsonForm && !textForm {
				continue
			}
			switch {
			case policy.Enabled == nil:
				unknown = fmt.Errorf("%s: %s does not say whether it is enabled", rehearsalPoliciesKey, policy.Name)
			case *policy.Enabled:
				return true, nil
			}
		}
	}
	return false, unknown
}
