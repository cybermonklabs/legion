package main

import (
	"cmp"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

const acceptedMessage = "dispatch delivery: relayed PR-checks completion accepted"
const missingDispatchRow = "Dispatch holds no completed PR-checks row for this CI-lane attempt"

type deliverySettings struct {
	DeployRepo           string `json:"deploy_repo"`
	DeployWorkflowPath   string `json:"deploy_workflow_path"`
	PRChecksWorkflowPath string `json:"pr_checks_workflow_path"`
}

func workflowPathIs(path, setting string) bool {
	return path == setting || (!strings.Contains(setting, "/") && path == ".github/workflows/"+setting)
}

func sameWorkflow(a, b string) bool {
	return workflowPathIs(a, b) || workflowPathIs(b, a)
}

type runKey struct {
	repo    string
	runID   int64
	attempt int64
}

func (key runKey) String() string {
	return fmt.Sprintf("%s run %d attempt %d", key.repo, key.runID, key.attempt)
}

func keyOf(repo string, runID, attempt int64) runKey {
	return runKey{repo: strings.ToLower(repo), runID: runID, attempt: attempt}
}

type storedRun struct {
	key        runKey
	deliveryID string
	updatedAt  time.Time
}

type marker struct {
	deliveryID string
	runID      int64
	action     string
}

type listedRun struct {
	key       runKey
	updatedAt time.Time
	body      map[string]any
}

type listing struct {
	runs     []listedRun
	pages    int
	problems []string
}

type logRead struct {
	accepted map[runKey][]time.Time
	times    []time.Time
	records  int
}

type checkInput struct {
	settings     deliverySettings
	since        time.Time
	until        time.Time
	afterDrain   time.Time
	logsUntil    time.Time
	maxLogGap    time.Duration
	stored       []storedRun
	dispatchRows map[runKey]bool
	copies       map[string][]byte
	markers      []marker
	logs         logRead
	listing      listing
}

type miss struct {
	key    runKey
	reason string
}

type report struct {
	verdict         string
	unknown         []string
	misses          []miss
	storedRead      int
	storedKept      int
	dispatchMatched int
	postDrainKept   int
	listedRead      int
	listedKept      int
	linesRead       int
	logsFirst       time.Time
	logsLast        time.Time
	logsMaxGap      time.Duration
	listingSeen     int
}

const (
	verdictPass    = "PASS"
	verdictFail    = "FAIL"
	verdictUnknown = "UNKNOWN"
	verdictSkip    = "SKIP"
)

func relayedByListener(body map[string]any, delivery string) bool {
	return len(contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: contracts.GithubWorkflowRun, Delivery: delivery, Body: body}, "")) > 0
}

func inWindow(at, since, until time.Time) bool {
	return !at.Before(since) && at.Before(until)
}

func copyDecision(copies map[string][]byte, run storedRun) (bool, string) {
	raw, found := copies[run.deliveryID]
	if !found {
		return false, fmt.Sprintf("events.bus holds no raw copy of its completed delivery %s", run.deliveryID)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		return false, fmt.Sprintf("the raw copy of delivery %s is no JSON object: %v", run.deliveryID, err)
	}
	return relayedByListener(body, run.deliveryID), ""
}

func readDispatchRows(source io.Reader, repo string) (map[runKey]bool, error) {
	rows := csv.NewReader(source)
	header, err := rows.Read()
	if err != nil || !slices.Equal(header, []string{"repo", "run_id", "run_attempt"}) {
		return nil, fmt.Errorf("Dispatch row export needs the repo,run_id,run_attempt CSV header, got %q (%v)", header, err)
	}
	completed := map[runKey]bool{}
	for {
		row, err := rows.Read()
		if err == io.EOF {
			return completed, nil
		}
		if err != nil {
			return nil, fmt.Errorf("read Dispatch row: %w", err)
		}
		runID, idErr := strconv.ParseInt(row[1], 10, 64)
		attempt, attemptErr := strconv.ParseInt(row[2], 10, 64)
		if !strings.EqualFold(row[0], repo) || idErr != nil || attemptErr != nil || runID <= 0 || attempt <= 0 {
			return nil, fmt.Errorf("invalid Dispatch row %q for repository %s", row, repo)
		}
		completed[keyOf(row[0], runID, attempt)] = true
	}
}

func (in checkInput) linesSince() time.Time {
	if in.afterDrain.IsZero() {
		return in.since
	}
	return in.afterDrain
}

func (in checkInput) dispatchHolds(key runKey) bool {
	for held := range in.dispatchRows {
		if held.repo == key.repo && held.runID == key.runID && held.attempt >= key.attempt {
			return true
		}
	}
	return false
}

func (in checkInput) hasAcceptedLine(key runKey) bool {
	return slices.ContainsFunc(in.logs.accepted[key], func(at time.Time) bool {
		return !at.Before(in.linesSince()) && !at.After(in.logsUntil)
	})
}

func check(in checkInput) report {
	out := report{listingSeen: in.listing.pages}
	unknown := func(format string, args ...any) { out.unknown = append(out.unknown, fmt.Sprintf(format, args...)) }

	listed := map[runKey]time.Time{}
	listedKept := map[runKey]time.Time{}
	listedKeptRuns := map[int64]bool{}
	for _, run := range in.listing.runs {
		if !inWindow(run.updatedAt, in.since, in.until) {
			continue
		}
		out.listedRead++
		listed[run.key] = run.updatedAt
		if relayedByListener(run.body, "") {
			listedKept[run.key] = run.updatedAt
			listedKeptRuns[run.key.runID] = true
		}
	}
	out.listedKept = len(listedKept)

	stored := map[runKey]bool{}
	storedRuns := map[int64]bool{}
	expected := map[runKey]time.Time{}
	storedKept := map[runKey]bool{}
	for _, run := range in.stored {
		stored[run.key], storedRuns[run.key.runID] = true, true
		windowed := inWindow(run.updatedAt, in.since, in.until)
		if windowed {
			out.storedRead++
		} else if listed[run.key].IsZero() {
			continue
		}
		relays, problem := copyDecision(in.copies, run)
		if problem != "" {
			unknown("%s: %s", run.key, problem)
			continue
		}
		if relays {
			expected[run.key] = run.updatedAt
			if windowed {
				storedKept[run.key] = true
			}
		}
	}
	out.storedKept = len(storedKept)

	completedMarkers := map[int64][]string{}
	for _, mark := range in.markers {
		if mark.action == "completed" {
			completedMarkers[mark.runID] = append(completedMarkers[mark.runID], mark.deliveryID)
		}
	}

	markerRuns := slices.Sorted(maps.Keys(completedMarkers))
	for _, runID := range markerRuns {
		if storedRuns[runID] || listedKeptRuns[runID] {
			unknown("run %d: its completed workflow_run delivery %s was too large to store whole (events.ci_markers), so no raw copy shows whether the listener relayed it",
				runID, strings.Join(completedMarkers[runID], ", "))
		}
	}
	for _, key := range sortedKeys(listedKept) {
		if stored[key] {
			continue
		}
		if len(completedMarkers[key.runID]) == 0 {
			out.misses = append(out.misses, miss{key: key, reason: "GitHub lists its completion and the listener's rule relays it, and events.ci_runs holds no completion of it"})
		}
		if !listedKept[key].Before(in.linesSince()) && !in.hasAcceptedLine(key) {
			out.misses = append(out.misses, miss{key: key, reason: "GitHub lists its completion and the listener's rule relays it, and no accepted-completion line names it"})
		}
	}
	for _, key := range sortedKeys(expected) {
		completed := expected[key]
		if !inWindow(completed, in.since, in.until) {
			completed = listed[key]
		}
		if in.dispatchRows != nil {
			if !in.dispatchHolds(key) {
				out.misses = append(out.misses, miss{key: key, reason: missingDispatchRow})
			} else {
				out.dispatchMatched++
			}
		}
		if completed.Before(in.linesSince()) {
			continue
		}
		out.postDrainKept++
		if !in.hasAcceptedLine(key) {
			out.misses = append(out.misses, miss{key: key, reason: "events.ci_runs holds its completion, the listener's rule relays its raw copy, and no accepted-completion line names it"})
		}
	}

	switch {
	case out.storedRead == 0:
		unknown("events.ci_runs holds no completed run of %s in %s in the window: the check read no run", in.settings.PRChecksWorkflowPath, in.settings.DeployRepo)
	case out.storedKept == 0:
		unknown("events.ci_runs holds %d completed runs of the workflow in the window, and the listener's rule relays none of them", out.storedRead)
	}
	if out.listedKept == 0 {
		unknown("GitHub's listing names no completed run of the workflow in the window that the listener's rule relays")
	}
	if in.dispatchRows != nil && out.postDrainKept == 0 {
		unknown("the CI lane holds no relayable completion after both drains, so the check has no accepted-completion line to verify")
	}
	out.unknown = append(out.unknown, in.listing.problems...)

	out.linesRead = in.logs.records
	coverage(in, &out, unknown)

	switch {
	case len(out.unknown) > 0:
		out.verdict = verdictUnknown
	case len(out.misses) > 0:
		out.verdict = verdictFail
	default:
		out.verdict = verdictPass
	}
	return out
}

func coverage(in checkInput, out *report, unknown func(format string, args ...any)) {
	times := slices.Clone(in.logs.times)
	slices.SortFunc(times, func(a, b time.Time) int { return a.Compare(b) })
	if len(times) == 0 {
		unknown("the logs hold no timed Dispatch line, so they cover none of the window")
		return
	}
	from, to := in.linesSince(), in.logsUntil
	first, found := slices.BinarySearchFunc(times, from, time.Time.Compare)
	if !found && first > 0 {
		first--
	}
	last, _ := slices.BinarySearchFunc(times, to, time.Time.Compare)
	last = min(last, len(times)-1)
	if first > last {
		unknown("the logs hold no line in the post-drain window")
		return
	}
	times = times[first : last+1]
	out.logsFirst, out.logsLast = times[0], times[len(times)-1]
	var gapStart time.Time
	for i := 1; i < len(times); i++ {
		if gap := times[i].Sub(times[i-1]); gap > out.logsMaxGap {
			out.logsMaxGap, gapStart = gap, times[i-1]
		}
	}
	if out.logsFirst.After(from) {
		unknown("the logs start at %s, after the post-drain window's start %s", stamp(out.logsFirst), stamp(from))
	}
	if out.logsLast.Before(to) {
		unknown("the logs end at %s, before %s, the window's end and the time a late completion takes to be handled", stamp(out.logsLast), stamp(to))
	}
	if out.logsMaxGap > in.maxLogGap {
		unknown("the logs hold no line for %s after %s, and Dispatch's reconcile logs every five minutes: the logs miss part of the window",
			out.logsMaxGap, stamp(gapStart))
	}
}

func sortedKeys[V any](keys map[runKey]V) []runKey {
	out := slices.Collect(maps.Keys(keys))
	slices.SortFunc(out, func(a, b runKey) int {
		return cmpKeys(a, b)
	})
	return out
}

func cmpKeys(a, b runKey) int {
	return cmp.Or(strings.Compare(a.repo, b.repo), cmp.Compare(a.runID, b.runID), cmp.Compare(a.attempt, b.attempt))
}

func stamp(at time.Time) string {
	return at.UTC().Format(time.RFC3339)
}

type controlResult struct {
	lineDropped, bothDropped, rowDropped report
	caught                               bool
	reasons                              []string
}

func control(in checkInput, runID int64) controlResult {
	var result controlResult
	kept := false
	for _, run := range in.stored {
		if run.key.runID != runID || !inWindow(run.updatedAt, in.linesSince(), in.until) {
			continue
		}
		if relays, problem := copyDecision(in.copies, run); problem == "" && relays {
			kept = true
		}
	}
	listed := false
	for _, run := range in.listing.runs {
		if run.key.runID == runID && inWindow(run.updatedAt, in.linesSince(), in.until) && relayedByListener(run.body, "") {
			listed = true
		}
	}
	if !kept {
		result.reasons = append(result.reasons, fmt.Sprintf("run %d is no completed run in events.ci_runs, in the window, that the listener's rule relays, so suppressing its line cannot show a miss: pick another run", runID))
	}
	if !listed {
		result.reasons = append(result.reasons, fmt.Sprintf("run %d is no completed run in GitHub's listing, in the window, that the listener's rule relays, so dropping both its records cannot show a miss: pick another run", runID))
	}

	withoutLines := in
	withoutLines.logs = in.logs
	withoutLines.logs.accepted = map[runKey][]time.Time{}
	for key, count := range in.logs.accepted {
		if key.runID != runID {
			withoutLines.logs.accepted[key] = count
		}
	}
	result.lineDropped = check(withoutLines)

	withoutRecords := withoutLines
	withoutRecords.stored = slices.DeleteFunc(slices.Clone(in.stored), func(run storedRun) bool { return run.key.runID == runID })
	withoutRecords.copies = map[string][]byte{}
	for _, run := range in.stored {
		if raw, found := in.copies[run.deliveryID]; found && run.key.runID != runID {
			withoutRecords.copies[run.deliveryID] = raw
		}
	}
	result.bothDropped = check(withoutRecords)

	if kept && !namesRun(result.lineDropped.misses, runID) {
		result.reasons = append(result.reasons, fmt.Sprintf("with run %d's accepted-completion lines suppressed, the check reports no miss of it (verdict %s)", runID, result.lineDropped.verdict))
	}
	if listed && (result.bothDropped.verdict == verdictPass || (!namesRun(result.bothDropped.misses, runID) && !mentionsRun(result.bothDropped.unknown, runID))) {
		result.reasons = append(result.reasons, fmt.Sprintf("with run %d's raw copy, CI-lane row and lines dropped, the check reports neither a miss nor an unknown of it (verdict %s)", runID, result.bothDropped.verdict))
	}
	if in.dispatchRows != nil {
		withoutDispatchRow := in
		withoutDispatchRow.dispatchRows = maps.Clone(in.dispatchRows)
		removed := false
		for key := range withoutDispatchRow.dispatchRows {
			if key.runID == runID {
				delete(withoutDispatchRow.dispatchRows, key)
				removed = true
			}
		}
		result.rowDropped = check(withoutDispatchRow)
		if !removed || !slices.ContainsFunc(result.rowDropped.misses, func(m miss) bool {
			return m.key.runID == runID && m.reason == missingDispatchRow
		}) {
			result.reasons = append(result.reasons, fmt.Sprintf("with run %d's Dispatch row suppressed, the check reports no missing Dispatch row for it", runID))
		}
	}
	result.caught = len(result.reasons) == 0
	return result
}

func namesRun(misses []miss, runID int64) bool {
	return slices.ContainsFunc(misses, func(m miss) bool { return m.key.runID == runID })
}

func mentionsRun(lines []string, runID int64) bool {
	return slices.ContainsFunc(lines, func(line string) bool {
		return strings.Contains(line, fmt.Sprintf("run %d attempt ", runID)) || strings.Contains(line, fmt.Sprintf("run %d:", runID))
	})
}
