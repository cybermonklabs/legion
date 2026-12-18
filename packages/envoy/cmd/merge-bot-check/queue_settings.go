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

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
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

// botGroup is a group of the merge bot as Dispatch records it, with the mode the bot recorded it
// in: only a group recorded in land mode goes to GitHub's queue through the bot.
type botGroup struct {
	groupRecord
	Mode string `json:"mode"`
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
	// Groups are the merge bot's groups that Dispatch recorded from From's day to the day of the
	// first write after the cutover's that changed max_entries_to_build; nil where no such write
	// bounds the read.
	Groups []botGroup `json:"groups"`
	// PullRequests are GitHub's reads of the members of the Groups recorded in land mode.
	PullRequests []pullRequest     `json:"pull_requests"`
	Readings     []readingDocument `json:"readings"`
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
	if cut, _ := cutoverWriteSince(versions, from); cut >= 0 {
		for i := cut + 1; i < len(versions); i++ {
			if build, _, err := queueChange(versions[i-1], versions[i]); err == nil && build {
				if r.Groups, r.PullRequests, err = c.botGroups(ctx, o.repo, from, versions[i].UpdatedAt); err != nil {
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

// botGroups reads the merge bot's groups that Dispatch recorded for repo on each UTC day from
// since's to until's, and GitHub's read of each member of a group recorded in land mode.
func (c *apiClient) botGroups(ctx context.Context, repo string, since, until time.Time) ([]botGroup, []pullRequest, error) {
	groups, pullRequests := []botGroup{}, []pullRequest{}
	read := map[int]bool{}
	since = since.UTC()
	for day := time.Date(since.Year(), since.Month(), since.Day(), 0, 0, 0, 0, time.UTC); !day.After(until); day = day.AddDate(0, 0, 1) {
		var page struct {
			Groups []botGroup `json:"groups"`
		}
		if err := c.dispatchGet(ctx, "groups", repo, day.Format(time.DateOnly), &page); err != nil {
			return nil, nil, err
		}
		if page.Groups == nil {
			//nolint:staticcheck // ST1005: Dispatch is the service's proper name.
			return nil, nil, fmt.Errorf("Dispatch's groups of %s for %s are unreadable", repo, day.Format(time.DateOnly))
		}
		groups = append(groups, page.Groups...)
		for _, group := range page.Groups {
			if group.Mode != mergebot.ModeLand {
				continue
			}
			for _, member := range group.Members {
				if read[member.Number] {
					continue
				}
				read[member.Number] = true
				pr, err := c.pullRequest(ctx, repo, member.Number)
				if err != nil {
					return nil, nil, err
				}
				pullRequests = append(pullRequests, pr)
			}
		}
	}
	return groups, pullRequests, nil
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

// madeMergeBotRequired answers whether versions[i] is a write that made merge-bot required, from
// its state and its predecessor's. unknown names what keeps that from being judged: a state that
// is unread or not a ruleset, or a version that requires merge-bot with no earlier version
// retained.
func madeMergeBotRequired(versions []rulesetVersion, i int) (made bool, unknown string) {
	state, err := versionState(versions[i])
	if err != nil {
		return false, err.Error()
	}
	if !requiresMergeBot(state) {
		return false, ""
	}
	if i == 0 {
		// GitHub keeps a ruleset's history for 180 days, so the write may have fallen out of it.
		return false, fmt.Sprintf("version %d, the oldest that GitHub's history of ruleset %d retains, already requires merge-bot: the write that made merge-bot required is older than GitHub's history", versions[i].VersionID, cutoverRulesetID)
	}
	previous, err := versionState(versions[i-1])
	if err != nil {
		return false, err.Error()
	}
	return !requiresMergeBot(previous), ""
}

// cutoverWriteSince is the index of the first version at or after from that made merge-bot
// required, or -1; unknown names a version on the way there that cannot be judged.
func cutoverWriteSince(versions []rulesetVersion, from time.Time) (int, string) {
	for i, v := range versions {
		if v.UpdatedAt.Before(from) {
			continue
		}
		made, unknown := madeMergeBotRequired(versions, i)
		if unknown != "" {
			return -1, unknown
		}
		if made {
			return i, ""
		}
	}
	return -1, ""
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
// that made merge-bot required leaves the merge queue's settings unchanged, at 5 entries to build
// and 10 to merge. The history's newest version must hold the rules of the ruleset read beside it,
// so that both describe one moment. A ruleset that does not require merge-bot has no cutover
// standing to judge, and its required-check rules fail it.
func checkRequiredSetHistory(out *result, history *rulesetHistory, current ruleset) {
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
	newest := history.Versions[len(history.Versions)-1]
	state, err := versionState(newest)
	if err != nil {
		out.unread("the newest version of ruleset %d's history: %v", cutoverRulesetID, err)
		return
	}
	if !sameRules(state, current) {
		out.unread("version %d, the newest in the history of ruleset %d, holds other rules than the ruleset read", newest.VersionID, cutoverRulesetID)
		return
	}
	if !requiresMergeBot(state) {
		return
	}
	// Each version back from the newest requires merge-bot until the write that made it required,
	// so this walk ends at that write or at a version it cannot judge.
	for i := len(history.Versions) - 1; i >= 0; i-- {
		made, unknown := madeMergeBotRequired(history.Versions, i)
		if unknown != "" {
			out.unread("%s", unknown)
			return
		}
		if made {
			checkCutoverWrite(out, history.Versions, i)
			return
		}
	}
}

// sameRules is whether two reads of a ruleset hold the same rules, in any order.
func sameRules(a, b ruleset) bool {
	byType := func(r ruleset) any {
		rules := slices.Clone(r.Rules)
		sort.SliceStable(rules, func(i, j int) bool { return rules[i].Type < rules[j].Type })
		return rules
	}
	return reflect.DeepEqual(byType(a), byType(b))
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
// the merge queue's settings unchanged, at 5 entries to build and 10 to merge. cut is above 0: the
// write is judged against the version before it.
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
		if changed, err := queueParameterChanges(versions[cut-1], v); err != nil {
			out.unread("%s: %v", name, err)
		} else if len(changed) > 0 {
			out.fail("%s changed the merge queue's %s", name, strings.Join(changed, ", "))
		}
	}
	if *build != cutoverBuild || *merge != cutoverMerge {
		out.fail("%s leaves %d entries to build and %d to merge, not %d and %d", name, *build, *merge, cutoverBuild, cutoverMerge)
	}
}

// volatileStateKeys change with every write or with the reader, so no comparison of two states
// reads them.
var volatileStateKeys = []string{"updated_at", "created_at", "current_user_can_bypass", "_links", "node_id"}

// differs is whether two versions' states differ in anything but volatileStateKeys and, unless
// sizes, the merge queue's two sizes.
func differs(previous, next rulesetVersion, sizes bool) (bool, error) {
	normal := func(v rulesetVersion) (map[string]any, error) {
		var state map[string]any
		if err := json.Unmarshal(v.State, &state); err != nil {
			return nil, fmt.Errorf("version %d's state is not a ruleset", v.VersionID)
		}
		for _, key := range volatileStateKeys {
			delete(state, key)
		}
		if sizes {
			return state, nil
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
	a, err := normal(previous)
	if err != nil {
		return false, err
	}
	b, err := normal(next)
	if err != nil {
		return false, err
	}
	return !reflect.DeepEqual(a, b), nil
}

// queueParameterChanges names, in order, the merge queue's parameters other than its two sizes
// that differ between two versions.
func queueParameterChanges(previous, next rulesetVersion) ([]string, error) {
	parameters := func(v rulesetVersion) (map[string]any, error) {
		var state struct {
			Rules []struct {
				Type       string         `json:"type"`
				Parameters map[string]any `json:"parameters"`
			} `json:"rules"`
		}
		if err := json.Unmarshal(v.State, &state); err != nil {
			return nil, fmt.Errorf("version %d's state is not a ruleset", v.VersionID)
		}
		for _, rule := range state.Rules {
			if rule.Type == "merge_queue" {
				return rule.Parameters, nil
			}
		}
		return nil, fmt.Errorf("version %d has no merge_queue rule", v.VersionID)
	}
	a, err := parameters(previous)
	if err != nil {
		return nil, err
	}
	b, err := parameters(next)
	if err != nil {
		return nil, err
	}
	var changed []string
	for _, side := range []map[string]any{a, b} {
		for key := range side {
			if key != "max_entries_to_build" && key != "max_entries_to_merge" && !slices.Contains(changed, key) && !reflect.DeepEqual(a[key], b[key]) {
				changed = append(changed, key)
			}
		}
	}
	slices.Sort(changed)
	return changed, nil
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

// queueSetting is one of the merge queue's two sizes, with its value at the cutover: a raise takes
// it from there to raisedSize, and a raise that a reading showed worse returns it there.
type queueSetting struct {
	name string
	base int
	size func(ruleset) *int
}

var queueSettings = [...]queueSetting{
	{"max_entries_to_build", cutoverBuild, func(s ruleset) *int { b, _ := queueSizes(s); return b }},
	{"max_entries_to_merge", cutoverMerge, func(s ruleset) *int { _, m := queueSizes(s); return m }},
}

type queueRaise struct {
	setting queueSetting
	index   int
}

func (raise queueRaise) name(versions []rulesetVersion) string {
	v := versions[raise.index]
	return fmt.Sprintf("version %d at %s, %s %d -> %d", v.VersionID, v.UpdatedAt.UTC().Format(time.RFC3339), raise.setting.name, raise.setting.base, raisedSize)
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
	cut, unknown := cutoverWriteSince(versions, r.From)
	switch {
	case unknown != "":
		out.unread("the cutover's write since %s cannot be judged: %s", r.From.UTC().Format(time.RFC3339), unknown)
		return out
	case cut < 0:
		out.unread("no write since %s made merge-bot required", r.From.UTC().Format(time.RFC3339))
		return out
	}
	checkCutoverWrite(&out, versions, cut)
	out.summary = append(out.summary, fmt.Sprintf("the cutover's write: version %d at %s", versions[cut].VersionID, versions[cut].UpdatedAt.UTC().Format(time.RFC3339)))
	// writes are the cutover's write and each later version that changed the ruleset. A raise's
	// readings lie between the writes beside it, so that each reading measures that raise alone.
	writes := []int{cut}
	var sizeWrites [len(queueSettings)][]int
	for i := cut + 1; i < len(versions); i++ {
		v := versions[i]
		build, merge, err := queueChange(versions[i-1], v)
		if err != nil {
			out.unread("%v", err)
			return out
		}
		changed, err := differs(versions[i-1], v, true)
		if err != nil {
			out.unread("%v", err)
			return out
		}
		if changed {
			writes = append(writes, i)
		}
		parameters, err := queueParameterChanges(versions[i-1], v)
		if err != nil {
			out.unread("%v", err)
			return out
		}
		if len(parameters) > 0 {
			out.fail("version %d at %s changes the merge queue's %s", v.VersionID, v.UpdatedAt.UTC().Format(time.RFC3339), strings.Join(parameters, ", "))
		}
		switch {
		case build && merge:
			out.fail("version %d at %s changes both queue settings", v.VersionID, v.UpdatedAt.UTC().Format(time.RFC3339))
		case build:
			sizeWrites[0] = append(sizeWrites[0], i)
		case merge:
			sizeWrites[1] = append(sizeWrites[1], i)
		}
	}
	// Every state from the cutover's write on was read above, with both queue sizes.
	last, _ := versionState(versions[len(versions)-1])
	firstRaise := [len(queueSettings)]int{-1, -1}
	for s, setting := range queueSettings {
		var standing *queueRaise
		standingWorse := false
		for _, i := range sizeWrites[s] {
			v := versions[i]
			previous, _ := versionState(versions[i-1])
			state, _ := versionState(v)
			from, to := *setting.size(previous), *setting.size(state)
			switch {
			case from == setting.base && to == raisedSize:
				standing = &queueRaise{setting: setting, index: i}
				standingWorse = checkQueueRaise(&out, r, versions, writes, *standing)
				if firstRaise[s] < 0 {
					firstRaise[s] = i
				}
			case from == raisedSize && to == setting.base && standing != nil && standingWorse:
				standing = nil
			case from == raisedSize && to == setting.base:
				out.fail("version %d at %s returns %s to %d, but no reading showed its raise worse", v.VersionID, v.UpdatedAt.UTC().Format(time.RFC3339), setting.name, setting.base)
				standing = nil
			default:
				out.fail("version %d at %s sets %s from %d to %d: after the cutover's write only %d -> %d, and back to %d after a worse reading, are allowed", v.VersionID, v.UpdatedAt.UTC().Format(time.RFC3339), setting.name, from, to, setting.base, raisedSize, setting.base)
			}
		}
		if firstRaise[s] < 0 {
			out.fail("no write after the cutover's raises %s to %d alone", setting.name, raisedSize)
		}
		if standing != nil && standingWorse {
			out.fail("%s: its after reading was worse, and %s stands at %d, not back at %d", standing.name(versions), setting.name, *setting.size(last), setting.base)
		}
	}
	if build, merge := firstRaise[0], firstRaise[1]; build >= 0 && merge >= 0 && merge < build {
		out.fail("max_entries_to_merge rose to %d before max_entries_to_build did", raisedSize)
	}
	if build := firstRaise[0]; build >= 0 {
		checkFirstWatchedMerge(&out, r, versions[cut], versions[build])
	}
	return out
}

// checkFirstWatchedMerge needs the first raise of max_entries_to_build to come after the first
// watched group merged: the first group the merge bot recorded in land mode whose members all
// merged at the heads it holds them at, since the cutover's write. A group merged when its last
// member did.
func checkFirstWatchedMerge(out *result, r *queueSettingsRecord, cut, raise rulesetVersion) {
	if r.Groups == nil {
		out.unread("the record holds no read of the merge bot's groups before the raise of max_entries_to_build")
		return
	}
	pulls := map[int]pullRequest{}
	for _, pr := range r.PullRequests {
		pulls[pr.Number] = pr
	}
	groups := slices.Clone(r.Groups)
	slices.SortStableFunc(groups, func(a, b botGroup) int { return a.PassAt.Compare(b.PassAt) })
	raised := fmt.Sprintf("version %d raised max_entries_to_build at %s, before the first watched group merged", raise.VersionID, raise.UpdatedAt.UTC().Format(time.RFC3339))
	for _, group := range groups {
		if group.Mode != mergebot.ModeLand || len(group.Members) == 0 {
			continue
		}
		var mergedAt time.Time
		members := make([]string, 0, len(group.Members))
		merged := true
		for _, member := range group.Members {
			pr, ok := pulls[member.Number]
			if !ok {
				out.unread("the record holds no read of pull request #%d of the merge bot's group %s", member.Number, group.ID)
				return
			}
			if pr.MergedAt == nil || pr.Head != member.Head || pr.MergedAt.Before(cut.UpdatedAt) {
				merged = false
				break
			}
			if pr.MergedAt.After(mergedAt) {
				mergedAt = *pr.MergedAt
			}
			members = append(members, "#"+strconv.Itoa(member.Number))
		}
		if !merged {
			continue
		}
		if !mergedAt.Before(raise.UpdatedAt) {
			out.fail("%s: group %s merged at %s", raised, group.ID, mergedAt.UTC().Format(time.RFC3339))
			return
		}
		out.summary = append(out.summary, fmt.Sprintf("the first watched group merged at %s: group %s of %s, recorded at %s", mergedAt.UTC().Format(time.RFC3339), group.ID, strings.Join(members, ", "), group.PassAt.UTC().Format(time.RFC3339)))
		return
	}
	out.fail("%s: no group that the merge bot recorded in land mode merged whole since the cutover's write", raised)
}

// checkQueueRaise holds one raise to changing its setting alone, with a reading whose window lies
// between the previous write of the ruleset and the raise, and readings whose windows lie between
// the raise and the next write. It answers whether any of those after readings is worse than the
// before reading that ends nearest the raise.
func checkQueueRaise(out *result, r *queueSettingsRecord, versions []rulesetVersion, writes []int, raise queueRaise) (worse bool) {
	v := versions[raise.index]
	at := v.UpdatedAt
	name := raise.name(versions)
	if other, err := differs(versions[raise.index-1], v, false); err != nil {
		out.unread("%s: %v", name, err)
	} else if other {
		out.fail("%s changes other parts of the ruleset too", name)
	}
	var previous, next time.Time
	for _, w := range writes {
		switch {
		case w < raise.index:
			previous = versions[w].UpdatedAt
		case w > raise.index && next.IsZero():
			next = versions[w].UpdatedAt
		}
	}
	var before *queueReading
	var after, past []queueReading
	for _, doc := range r.Readings {
		reading, err := parseReading(doc, r.Repo)
		if err != nil {
			out.unread("%v", err)
			continue
		}
		startsAfter := !reading.start.Before(at)
		switch {
		case !reading.start.Before(previous) && !reading.end.After(at):
			if before == nil || reading.end.After(before.end) {
				before = &reading
			}
		case startsAfter && (next.IsZero() || !reading.end.After(next)):
			after = append(after, reading)
		case startsAfter && reading.start.Before(next):
			past = append(past, reading)
		}
	}
	if before == nil {
		out.fail("%s has no reading whose window ends before it and starts at or after the previous write of the ruleset at %s", name, previous.UTC().Format(time.RFC3339))
	}
	if len(after) == 0 {
		if next.IsZero() {
			out.fail("%s has no reading whose window starts after it", name)
		} else {
			out.fail("%s has no reading whose window starts after it and ends before the next write of the ruleset at %s", name, next.UTC().Format(time.RFC3339))
		}
		for _, reading := range past {
			out.fail("%s's after reading %s runs past the next write of the ruleset at %s", name, reading.name(), next.UTC().Format(time.RFC3339))
		}
	}
	if before == nil || len(after) == 0 {
		return false
	}
	slices.SortStableFunc(after, func(a, b queueReading) int { return a.start.Compare(b.start) })
	for _, reading := range after {
		isWorse, verdict, unknown := readingWorse(*before, reading)
		if unknown != "" {
			out.unread("%s: %s", name, unknown)
			continue
		}
		out.summary = append(out.summary, fmt.Sprintf("%s: %s against %s: %s", name, reading.name(), before.name(), verdict))
		worse = worse || isWorse
	}
	return worse
}
