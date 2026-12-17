package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// queueReadingsIssue holds INFRA-6469's R1 readings, each a document that names its window.
const queueReadingsIssue = "INFRA-6469"

// The queue settings at the cutover and after each raise.
const (
	cutoverBuild = 5
	cutoverMerge = 10
	raisedSize   = 50
)

// readingMinMerges is the window of a reading after a change: from the change to its 100th merge.
const readingMinMerges = 100

// worseMargin is how far a reading's number may move against its before reading before the
// reading counts as worse.
const worseMargin = 0.10

type rulesetVersion struct {
	VersionID int64 `json:"version_id"`
	Actor     struct {
		ID   *int64 `json:"id"`
		Type string `json:"type"`
	} `json:"actor"`
	UpdatedAt time.Time `json:"updated_at"`
	// State is the ruleset as this version left it; absent where the run did not read it.
	State json.RawMessage `json:"state,omitempty"`
}

// rulesetHistory is GitHub's history of ruleset 12331919, or its refusal: GitHub answers the history
// only to a caller with admin read of the repository.
type rulesetHistory struct {
	HTTPStatus int              `json:"http_status,omitempty"`
	Message    string           `json:"message,omitempty"`
	Versions   []rulesetVersion `json:"versions"`
}

type mainCommit struct {
	SHA string    `json:"sha"`
	At  time.Time `json:"at"`
}

// readingDocument is one document of queueReadingsIssue that names a window as an R1 reading does.
type readingDocument struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Markdown string `json:"markdown"`
}

type queueSettingsRecord struct {
	Repo    string         `json:"repo"`
	From    time.Time      `json:"from"`
	History rulesetHistory `json:"history"`
	// MainCommits are main's commits from From to the first queue-setting write after the
	// cutover's; nil where no such write exists to bound the read.
	MainCommits []mainCommit      `json:"main_commits"`
	Readings    []readingDocument `json:"readings"`
}

func collectQueueSettings(ctx context.Context, c *apiClient, o options, r *queueSettingsRecord) error {
	r.Repo = o.repo
	from, err := time.Parse(time.RFC3339, o.from)
	if err != nil {
		return fmt.Errorf("--from must be RFC 3339: %w", err)
	}
	r.From = from
	if r.History, err = c.readRulesetHistory(ctx, o.repo); err != nil {
		return err
	}
	first := sort.Search(len(r.History.Versions), func(i int) bool { return !r.History.Versions[i].UpdatedAt.Before(from) })
	for i := max(first-1, 0); i < len(r.History.Versions) && r.History.HTTPStatus == 0; i++ {
		if err := c.readVersionState(ctx, o.repo, &r.History, i); err != nil {
			return err
		}
	}
	if r.History.HTTPStatus != 0 {
		return nil
	}
	versions := r.History.Versions
	if cut := cutoverWriteSince(versions, from); cut >= 0 {
		for i := cut + 1; i < len(versions); i++ {
			if build, merge, err := queueChange(versions[i-1], versions[i]); err == nil && (build || merge) {
				r.MainCommits, err = c.mainCommits(ctx, o.repo, from, versions[i].UpdatedAt)
				if err != nil {
					return err
				}
				break
			}
		}
	}
	r.Readings, err = c.readingDocuments(ctx, o.repo)
	return err
}

// readRulesetHistory reads the history of ruleset 12331919, oldest first. A refusal is recorded as
// GitHub's answer, not as a failed read.
func (c *apiClient) readRulesetHistory(ctx context.Context, repo string) (rulesetHistory, error) {
	var refused *statusError
	versions, err := pageList[rulesetVersion](ctx, c, fmt.Sprintf("/repos/%s/rulesets/%d/history", repo, cutoverRulesetID), "")
	if errors.As(err, &refused) {
		return rulesetHistory{HTTPStatus: refused.status, Message: refused.message}, nil
	}
	if err != nil {
		return rulesetHistory{}, err
	}
	if versions == nil {
		versions = []rulesetVersion{}
	}
	slices.SortStableFunc(versions, func(a, b rulesetVersion) int { return a.UpdatedAt.Compare(b.UpdatedAt) })
	return rulesetHistory{Versions: versions}, nil
}

// readVersionState reads the state of history's version i into it. A refusal is recorded on
// history as GitHub's answer, not as a failed read.
func (c *apiClient) readVersionState(ctx context.Context, repo string, history *rulesetHistory, i int) error {
	var version rulesetVersion
	var refused *statusError
	err := c.get(ctx, fmt.Sprintf("/repos/%s/rulesets/%d/history/%d", repo, cutoverRulesetID, history.Versions[i].VersionID), &version)
	if errors.As(err, &refused) {
		*history = rulesetHistory{HTTPStatus: refused.status, Message: refused.message}
		return nil
	}
	if err != nil {
		return err
	}
	if len(version.State) == 0 || string(version.State) == "null" {
		return fmt.Errorf("version %d of ruleset %d has no state", history.Versions[i].VersionID, cutoverRulesetID)
	}
	history.Versions[i].State = version.State
	return nil
}

func (c *apiClient) mainCommits(ctx context.Context, repo string, since, until time.Time) ([]mainCommit, error) {
	query := url.Values{"sha": {"main"}, "since": {since.UTC().Format(time.RFC3339)}, "until": {until.UTC().Format(time.RFC3339)}}
	rows, err := pageList[struct {
		SHA    string `json:"sha"`
		Commit struct {
			Committer struct {
				Date time.Time `json:"date"`
			} `json:"committer"`
		} `json:"commit"`
	}](ctx, c, "/repos/"+repo+"/commits?"+query.Encode(), "")
	if err != nil {
		return nil, err
	}
	commits := []mainCommit{}
	for _, row := range rows {
		if row.SHA == "" || row.Commit.Committer.Date.IsZero() {
			return nil, fmt.Errorf("main's commit list holds a commit with no sha or committer date")
		}
		commits = append(commits, mainCommit{SHA: row.SHA, At: row.Commit.Committer.Date})
	}
	return commits, nil
}

// readingDocuments reads every document of queueReadingsIssue from Dispatch and keeps those whose
// first line names a window of repo as ci-reading.py writes it.
func (c *apiClient) readingDocuments(ctx context.Context, repo string) ([]readingDocument, error) {
	readings := []readingDocument{}
	for offset := 0; ; {
		var page struct {
			Items []struct {
				ID       string  `json:"id"`
				Name     string  `json:"name"`
				Kind     string  `json:"kind"`
				Markdown *string `json:"markdown"`
			} `json:"items"`
			Total *int `json:"total"`
		}
		query := url.Values{"include": {"text"}, "limit": {"20"}, "offset": {strconv.Itoa(offset)}}
		if err := c.dispatchRead(ctx, "/api/v2/issues/"+queueReadingsIssue+"/artifacts?"+query.Encode(), &page); err != nil {
			return nil, err
		}
		if page.Total == nil || page.Items == nil {
			//nolint:staticcheck // ST1005: Dispatch is the service's proper name.
			return nil, fmt.Errorf("Dispatch's documents of %s are unreadable", queueReadingsIssue)
		}
		for _, item := range page.Items {
			if item.Kind != "doc" {
				continue
			}
			if item.Markdown == nil {
				//nolint:staticcheck // ST1005: Dispatch is the service's proper name.
				return nil, fmt.Errorf("Dispatch sent document %s of %s without its text", item.ID, queueReadingsIssue)
			}
			if _, _, ok := readingWindow(*item.Markdown, repo); ok {
				readings = append(readings, readingDocument{ID: item.ID, Name: item.Name, Markdown: *item.Markdown})
			}
		}
		offset += len(page.Items)
		if offset >= *page.Total {
			return readings, nil
		}
		if len(page.Items) == 0 {
			//nolint:staticcheck // ST1005: Dispatch is the service's proper name.
			return nil, fmt.Errorf("Dispatch's documents of %s ended at %d of %d", queueReadingsIssue, offset, *page.Total)
		}
	}
}

func (c *apiClient) dispatchRead(ctx context.Context, path string, dst any) error {
	if c.dispatch == "" {
		return fmt.Errorf("DISPATCH_URL is unset for %s", path)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.dispatch+path, nil)
	if err != nil {
		//nolint:staticcheck // ST1005: Dispatch is the service's proper name.
		return fmt.Errorf("Dispatch URL is invalid")
	}
	if c.dispatchToken != "" {
		req.Header.Set("Authorization", "Bearer "+c.dispatchToken)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		//nolint:staticcheck // ST1005: Dispatch is the service's proper name.
		return fmt.Errorf("Dispatch %s: request failed", req.URL.Path)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		//nolint:staticcheck // ST1005: Dispatch is the service's proper name.
		return fmt.Errorf("Dispatch %s: HTTP %d", req.URL.Path, resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, inputLimit+1))
	if err != nil || len(b) > inputLimit {
		//nolint:staticcheck // ST1005: Dispatch is the service's proper name.
		return fmt.Errorf("Dispatch %s: response unreadable", req.URL.Path)
	}
	if err := json.Unmarshal(b, dst); err != nil {
		//nolint:staticcheck // ST1005: Dispatch is the service's proper name.
		return fmt.Errorf("Dispatch %s: invalid JSON", req.URL.Path)
	}
	return nil
}

func versionState(v rulesetVersion) (ruleset, error) {
	var state ruleset
	if len(v.State) == 0 || string(v.State) == "null" {
		return state, fmt.Errorf("version %d's state is unread", v.VersionID)
	}
	if err := json.Unmarshal(v.State, &state); err != nil {
		return state, fmt.Errorf("version %d's state is not a ruleset", v.VersionID)
	}
	return state, nil
}

// queueSizes answers a ruleset's max_entries_to_build and max_entries_to_merge.
func queueSizes(state ruleset) (build, merge *int) {
	for _, rule := range state.Rules {
		if rule.Type == "merge_queue" {
			return rule.Parameters.MaxBuild, rule.Parameters.MaxMerge
		}
	}
	return nil, nil
}

func requiresMergeBot(state ruleset) bool {
	for _, rule := range state.Rules {
		if rule.Type == "required_status_checks" && slices.ContainsFunc(rule.Parameters.RequiredChecks, func(check requiredCheck) bool { return check.Context == "merge-bot" }) {
			return true
		}
	}
	return false
}

// madeMergeBotRequired is whether versions[i] is a write that made merge-bot required, judged from
// its state and its predecessor's; a state that is unread or unreadable answers false.
func madeMergeBotRequired(versions []rulesetVersion, i int) bool {
	state, err := versionState(versions[i])
	if err != nil || !requiresMergeBot(state) {
		return false
	}
	if i == 0 {
		return true
	}
	previous, err := versionState(versions[i-1])
	return err == nil && !requiresMergeBot(previous)
}

// cutoverWriteSince is the index of the first version at or after from that made merge-bot
// required, or -1.
func cutoverWriteSince(versions []rulesetVersion, from time.Time) int {
	for i, v := range versions {
		if !v.UpdatedAt.Before(from) && madeMergeBotRequired(versions, i) {
			return i
		}
	}
	return -1
}

// readCutoverHistory reads the history of ruleset 12331919 and, from its newest version back, each
// state until one that does not require merge-bot: enough to find the latest write that made
// merge-bot required and the version before it.
func (c *apiClient) readCutoverHistory(ctx context.Context, repo string) (*rulesetHistory, error) {
	history, err := c.readRulesetHistory(ctx, repo)
	if err != nil {
		return &history, err
	}
	for i := len(history.Versions) - 1; i >= 0 && history.HTTPStatus == 0; i-- {
		if err := c.readVersionState(ctx, repo, &history, i); err != nil {
			return &history, err
		}
		if history.HTTPStatus == 0 {
			if state, err := versionState(history.Versions[i]); err == nil && !requiresMergeBot(state) {
				break
			}
		}
	}
	return &history, nil
}

// checkRequiredSetHistory holds required-set's record to the cutover's write: the latest write
// that made merge-bot required leaves the queue settings unchanged at 5 entries to build and 10 to
// merge. A ruleset whose newest version does not require merge-bot has had no cutover to judge.
func checkRequiredSetHistory(out *result, history *rulesetHistory) {
	switch {
	case history == nil:
		out.unread("the record holds no history of ruleset %d", cutoverRulesetID)
		return
	case history.HTTPStatus != 0:
		out.unread("GitHub refused the history of ruleset %d: HTTP %d %q", cutoverRulesetID, history.HTTPStatus, history.Message)
		return
	case len(history.Versions) == 0:
		out.unread("the history of ruleset %d holds no version", cutoverRulesetID)
		return
	}
	for i := len(history.Versions) - 1; i >= 0; i-- {
		if madeMergeBotRequired(history.Versions, i) {
			checkCutoverWrite(out, history.Versions, i)
			return
		}
	}
	if newest, err := versionState(history.Versions[len(history.Versions)-1]); err != nil || requiresMergeBot(newest) {
		out.unread("the history of ruleset %d shows no write that made merge-bot required, or a state it needs is unread", cutoverRulesetID)
	}
}

// queueChange answers which queue settings version next changed from previous.
func queueChange(previous, next rulesetVersion) (build, merge bool, err error) {
	before, err := versionState(previous)
	if err != nil {
		return false, false, err
	}
	after, err := versionState(next)
	if err != nil {
		return false, false, err
	}
	b0, m0 := queueSizes(before)
	b1, m1 := queueSizes(after)
	if b0 == nil || m0 == nil || b1 == nil || m1 == nil {
		return false, false, fmt.Errorf("version %d or %d records no queue sizes", previous.VersionID, next.VersionID)
	}
	return *b0 != *b1, *m0 != *m1, nil
}

// checkCutoverWrite needs the cutover's write, the version that made merge-bot required, to leave
// the queue settings unchanged at 5 entries to build and 10 to merge.
func checkCutoverWrite(out *result, versions []rulesetVersion, cut int) {
	v := versions[cut]
	name := fmt.Sprintf("the cutover's write (version %d at %s)", v.VersionID, v.UpdatedAt.UTC().Format(time.RFC3339))
	state, err := versionState(v)
	if err != nil {
		out.unread("%s: %v", name, err)
		return
	}
	build, merge := queueSizes(state)
	if build == nil || merge == nil {
		out.unread("%s records no queue sizes", name)
		return
	}
	if cut > 0 {
		if previous, err := versionState(versions[cut-1]); err != nil {
			out.unread("the version before %s: %v", name, err)
		} else if b0, m0 := queueSizes(previous); b0 == nil || m0 == nil {
			out.unread("the version before %s records no queue sizes", name)
		} else {
			if *b0 != *build {
				out.fail("%s changed max_entries_to_build from %d to %d", name, *b0, *build)
			}
			if *m0 != *merge {
				out.fail("%s changed max_entries_to_merge from %d to %d", name, *m0, *merge)
			}
		}
	}
	if *build != cutoverBuild || *merge != cutoverMerge {
		out.fail("%s leaves %d entries to build and %d to merge, not %d and %d", name, *build, *merge, cutoverBuild, cutoverMerge)
	}
}

// volatileStateKeys change with every write or with the reader, so they are left out when a raise
// is held to changing one queue setting and nothing else.
var volatileStateKeys = []string{"updated_at", "created_at", "current_user_can_bypass", "_links", "node_id"}

// otherChanges is whether two states differ in anything but the queue's two sizes.
func otherChanges(previous, next rulesetVersion) (bool, error) {
	normal := func(raw json.RawMessage) (map[string]any, error) {
		var state map[string]any
		if err := json.Unmarshal(raw, &state); err != nil {
			return nil, err
		}
		for _, key := range volatileStateKeys {
			delete(state, key)
		}
		rules, _ := state["rules"].([]any)
		for _, rule := range rules {
			if rule, ok := rule.(map[string]any); ok && rule["type"] == "merge_queue" {
				if parameters, ok := rule["parameters"].(map[string]any); ok {
					delete(parameters, "max_entries_to_build")
					delete(parameters, "max_entries_to_merge")
				}
			}
		}
		return state, nil
	}
	a, err := normal(previous.State)
	if err != nil {
		return false, err
	}
	b, err := normal(next.State)
	if err != nil {
		return false, err
	}
	return !reflect.DeepEqual(a, b), nil
}

var (
	readingTitle   = regexp.MustCompile(`^# CI and merge-path reading of (\S+), (\S+) to (\S+)\n`)
	readingMerged  = regexp.MustCompile("(?m)^\\*\\*([0-9,]+) pull requests merged into `main`\\*\\*")
	readingEnqueue = regexp.MustCompile(`(?m)^\| last enqueue -> merge \| ([0-9.,]+) / [0-9.,]+ \|`)
	readingSlot    = regexp.MustCompile(`(?m)^\| wait for a build slot: [^|]*\| ([0-9.,]+) / [0-9.,]+ \|`)
)

// readingWindow answers the window a reading of repo names in its first line.
func readingWindow(markdown, repo string) (time.Time, time.Time, bool) {
	m := readingTitle.FindStringSubmatch(markdown)
	if m == nil || !strings.EqualFold(m[1], repo) {
		return time.Time{}, time.Time{}, false
	}
	start, err1 := time.Parse(time.RFC3339, m[2])
	end, err2 := time.Parse(time.RFC3339, m[3])
	return start, end, err1 == nil && err2 == nil && end.After(start)
}

// queueReading is the part of an R1 reading the verdict reads; a number the reading does not hold
// is nil.
type queueReading struct {
	doc        readingDocument
	start, end time.Time
	merged     *int
	enqueueP50 *float64
	slotP50    *float64
}

func parseReading(doc readingDocument, repo string) (queueReading, error) {
	start, end, ok := readingWindow(doc.Markdown, repo)
	if !ok {
		return queueReading{}, fmt.Errorf("document %s names no window of %s", doc.ID, repo)
	}
	reading := queueReading{doc: doc, start: start, end: end}
	if m := readingMerged.FindStringSubmatch(doc.Markdown); m != nil {
		if n, err := strconv.Atoi(strings.ReplaceAll(m[1], ",", "")); err == nil {
			reading.merged = &n
		}
	}
	number := func(re *regexp.Regexp) *float64 {
		if m := re.FindStringSubmatch(doc.Markdown); m != nil {
			if f, err := strconv.ParseFloat(strings.ReplaceAll(m[1], ",", ""), 64); err == nil {
				return &f
			}
		}
		return nil
	}
	reading.enqueueP50, reading.slotP50 = number(readingEnqueue), number(readingSlot)
	return reading, nil
}

func (r queueReading) name() string {
	return fmt.Sprintf("%s (%s, %s to %s)", r.doc.Name, r.doc.ID, r.start.UTC().Format(time.RFC3339), r.end.UTC().Format(time.RFC3339))
}

// readingWorse judges an after reading against its before reading: worse when merges per hour fall
// by more than worseMargin, or when the median from last enqueue to merge rises by more than
// worseMargin. The build-slot wait is printed and does not decide: it moves with load more than
// with a queue setting. A reading that lacks a deciding number or covers fewer than
// readingMinMerges merges is unknown, which never counts as better.
func readingWorse(before, after queueReading) (worse bool, verdict, unknown string) {
	for _, r := range []queueReading{before, after} {
		switch {
		case r.merged == nil:
			return false, "", fmt.Sprintf("reading %s holds no count of merged pull requests", r.name())
		case *r.merged < readingMinMerges:
			return false, "", fmt.Sprintf("reading %s covers %d merges, fewer than %d", r.name(), *r.merged, readingMinMerges)
		case r.enqueueP50 == nil:
			return false, "", fmt.Sprintf("reading %s holds no median of last enqueue -> merge", r.name())
		}
	}
	rate := func(r queueReading) float64 { return float64(*r.merged) / r.end.Sub(r.start).Hours() }
	change := func(from, to float64) float64 {
		if from == 0 {
			if to == 0 {
				return 0
			}
			return 1
		}
		return (to - from) / from
	}
	rateChange, waitChange := change(rate(before), rate(after)), change(*before.enqueueP50, *after.enqueueP50)
	worse = rateChange < -worseMargin || waitChange > worseMargin
	slot := "unread"
	if before.slotP50 != nil && after.slotP50 != nil {
		slot = fmt.Sprintf("%.1f -> %.1f min", *before.slotP50, *after.slotP50)
	}
	word := "not worse"
	if worse {
		word = "worse"
	}
	verdict = fmt.Sprintf("merges per hour %.2f -> %.2f (%+.1f%%), last enqueue -> merge p50 %.1f -> %.1f min (%+.1f%%), build-slot wait p50 %s; margin %.0f%%: %s",
		rate(before), rate(after), 100*rateChange, *before.enqueueP50, *after.enqueueP50, 100*waitChange, slot, 100*worseMargin, word)
	return worse, verdict, ""
}

type queueRaise struct {
	setting   string
	index     int
	from      int
	stateSize func(ruleset) *int
}

func checkQueueSettings(r *queueSettingsRecord, _ options) result {
	var out result
	if r.History.HTTPStatus != 0 {
		out.unread("GitHub refused the history of ruleset %d: HTTP %d %q", cutoverRulesetID, r.History.HTTPStatus, r.History.Message)
		return out
	}
	versions := r.History.Versions
	if versions == nil {
		out.unread("the record holds no history of ruleset %d", cutoverRulesetID)
		return out
	}
	if r.From.IsZero() || !slices.ContainsFunc(versions, func(v rulesetVersion) bool { return !v.UpdatedAt.Before(r.From) }) {
		out.unread("the history of ruleset %d holds no write since %s", cutoverRulesetID, r.From.UTC().Format(time.RFC3339))
		return out
	}
	cut := cutoverWriteSince(versions, r.From)
	if cut < 0 {
		out.unread("no write since %s made merge-bot required, or a state it needs is unread", r.From.UTC().Format(time.RFC3339))
		return out
	}
	checkCutoverWrite(&out, versions, cut)
	out.summary = append(out.summary, fmt.Sprintf("the cutover's write: version %d at %s", versions[cut].VersionID, versions[cut].UpdatedAt.UTC().Format(time.RFC3339)))
	sizeOf := map[string]func(ruleset) *int{
		"max_entries_to_build": func(s ruleset) *int { b, _ := queueSizes(s); return b },
		"max_entries_to_merge": func(s ruleset) *int { _, m := queueSizes(s); return m },
	}
	raises := map[string]*queueRaise{}
	var writes []int
	for i := cut + 1; i < len(versions); i++ {
		build, merge, err := queueChange(versions[i-1], versions[i])
		if err != nil {
			out.unread("%v", err)
			return out
		}
		v := versions[i]
		if build && merge {
			out.fail("version %d at %s changes both queue settings", v.VersionID, v.UpdatedAt.UTC().Format(time.RFC3339))
		}
		if !build && !merge {
			continue
		}
		writes = append(writes, i)
		setting := "max_entries_to_build"
		if merge {
			setting = "max_entries_to_merge"
		}
		state, _ := versionState(v)
		previous, _ := versionState(versions[i-1])
		if build != merge && raises[setting] == nil && *sizeOf[setting](state) == raisedSize {
			raises[setting] = &queueRaise{setting: setting, index: i, from: *sizeOf[setting](previous), stateSize: sizeOf[setting]}
		}
	}
	last, err := versionState(versions[len(versions)-1])
	if err != nil {
		out.unread("the newest version: %v", err)
		return out
	}
	for _, setting := range []string{"max_entries_to_build", "max_entries_to_merge"} {
		raise := raises[setting]
		if raise == nil {
			out.fail("no write after the cutover's raises %s to %d alone", setting, raisedSize)
			continue
		}
		checkQueueRaise(&out, r, versions, writes, raise, last)
	}
	if build, merge := raises["max_entries_to_build"], raises["max_entries_to_merge"]; build != nil && merge != nil && merge.index < build.index {
		out.fail("max_entries_to_merge rose to %d before max_entries_to_build did", raisedSize)
	}
	if build := raises["max_entries_to_build"]; build != nil {
		checkFirstWatchedMerge(&out, r, versions[build.index])
	}
	return out
}

// checkFirstWatchedMerge needs the raise of the entries to build to come after the first watched
// group merged: the first commit on main from the cutover on.
func checkFirstWatchedMerge(out *result, r *queueSettingsRecord, raise rulesetVersion) {
	if r.MainCommits == nil {
		out.unread("the record holds no read of main's commits before the raise of max_entries_to_build")
		return
	}
	var first *mainCommit
	for i := range r.MainCommits {
		c := &r.MainCommits[i]
		if !c.At.Before(r.From) && (first == nil || c.At.Before(first.At)) {
			first = c
		}
	}
	if first == nil || !first.At.Before(raise.UpdatedAt) {
		out.fail("version %d raised max_entries_to_build at %s, before the first watched group merged", raise.VersionID, raise.UpdatedAt.UTC().Format(time.RFC3339))
		return
	}
	out.summary = append(out.summary, fmt.Sprintf("the first watched group merged at %s (%s)", first.At.UTC().Format(time.RFC3339), first.SHA))
}

// checkQueueRaise holds one raise to changing its setting alone, with a reading whose window ends
// before it and one whose window starts after it and ends before the next queue-setting write, and
// to its earlier value standing again where that reading was worse.
func checkQueueRaise(out *result, r *queueSettingsRecord, versions []rulesetVersion, writes []int, raise *queueRaise, last ruleset) {
	v := versions[raise.index]
	at := v.UpdatedAt
	name := fmt.Sprintf("version %d at %s, %s %d -> %d", v.VersionID, at.UTC().Format(time.RFC3339), raise.setting, raise.from, raisedSize)
	if other, err := otherChanges(versions[raise.index-1], v); err != nil {
		out.unread("%s: %v", name, err)
	} else if other {
		out.fail("%s changes other parts of the ruleset too", name)
	}
	next := time.Time{}
	for _, w := range writes {
		if w > raise.index {
			next = versions[w].UpdatedAt
			break
		}
	}
	var before, after *queueReading
	for _, doc := range r.Readings {
		reading, err := parseReading(doc, r.Repo)
		if err != nil {
			out.unread("%v", err)
			continue
		}
		if !reading.end.After(at) && (before == nil || reading.end.After(before.end)) {
			before = &reading
		}
		if !reading.start.Before(at) && (after == nil || reading.start.Before(after.start)) {
			after = &reading
		}
	}
	if before == nil {
		out.fail("%s has no reading whose window ends before it", name)
	}
	if after == nil {
		out.fail("%s has no reading whose window starts after it", name)
	} else if !next.IsZero() && after.end.After(next) {
		out.fail("%s's after reading %s runs past the next queue-setting write at %s", name, after.name(), next.UTC().Format(time.RFC3339))
	}
	if before == nil || after == nil {
		return
	}
	worse, verdict, unknown := readingWorse(*before, *after)
	if unknown != "" {
		out.unread("%s: %s", name, unknown)
		return
	}
	out.summary = append(out.summary, fmt.Sprintf("%s: %s against %s: %s", name, after.name(), before.name(), verdict))
	if !worse {
		return
	}
	if now := raise.stateSize(last); now == nil || *now != raise.from {
		standing := "unread"
		if now != nil {
			standing = strconv.Itoa(*now)
		}
		out.fail("%s: its after reading was worse, and %s stands at %s, not back at %d", name, raise.setting, standing, raise.from)
	}
}
