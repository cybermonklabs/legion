// Package stallrates captures, summarizes and checks the rates the stall-notice model's bounds
// rest on (tests/models/stall-notice/README.md, "Rates the bounds rest on"). It reads GitHub and
// Dispatch only. The merged and head-push cohort and the head-push method reuse INFRA-6565's
// real-conflict-cases and head-pushes research. Unlike a current-open snapshot, the concurrency
// measure replays each pull request's close, reopen and base-change events over the fixed
// half-open window.
package stallrates

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	startText  = "2026-11-22T10:29:26Z"
	endText    = "2026-11-29T10:29:26Z"
	repository = "cybermonklabs/legion"
	hours      = 168
)

var windowStart, windowEnd = mustTimestamp(startText), mustTimestamp(endText)

// phasePRs is the fixed phase sample: the four issues of the conflict-case research and their pull
// requests, in the order the summary reports them.
var phasePRs = []struct {
	issue  string
	number int
}{{"INFRA-1588", 3924}, {"INFRA-4115", 5996}, {"INFRA-6322", 5985}, {"INFRA-6180", 6234}}

// timestamp is value's seconds since the epoch, to the microsecond.
func timestamp(value string) (float64, error) {
	at, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return 0, err
	}
	return float64(at.Unix()*1_000_000+int64(at.Nanosecond()/1000)) / 1e6, nil
}

func mustTimestamp(value string) float64 {
	at, err := timestamp(value)
	if err != nil {
		panic(err)
	}
	return at
}

func inWindow(at float64) bool {
	return windowStart <= at && at < windowEnd
}

// instant is a timestamp of a capture, with the text it was read from: events are ordered, and a
// base change compared with a merge, by that text.
type instant struct {
	text string
	at   float64
}

func (i *instant) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		return nil
	}
	var text string
	if err := json.Unmarshal(data, &text); err != nil {
		return err
	}
	at, err := timestamp(text)
	if err != nil {
		return err
	}
	*i = instant{text: text, at: at}
	return nil
}

// event is one close, reopen, merge or base change of a pull request's timeline. GitHub records a
// person's base change as a BaseRefChangedEvent and its own retarget, when it deletes the base
// branch, as an AutomaticBaseChangeSucceededEvent with other field names.
type event struct {
	Typename        string  `json:"__typename"`
	CreatedAt       instant `json:"createdAt"`
	PreviousRefName string  `json:"previousRefName"`
	CurrentRefName  string  `json:"currentRefName"`
	OldBase         string  `json:"oldBase"`
	NewBase         string  `json:"newBase"`
}

// baseChange is the base an event moves the pull request from and to, if it changes the base.
func (e event) baseChange() (from, to string, ok bool) {
	switch e.Typename {
	case "BaseRefChangedEvent":
		return e.PreviousRefName, e.CurrentRefName, true
	case "AutomaticBaseChangeSucceededEvent":
		return e.OldBase, e.NewBase, true
	}
	return "", "", false
}

// history is one pull request of concurrency.json.
type history struct {
	Number      int     `json:"number"`
	BaseRefName string  `json:"baseRefName"`
	CreatedAt   instant `json:"createdAt"`
	Events      []event `json:"events"`
}

// merged is one pull request of merged.json.
type merged struct {
	Number      int     `json:"number"`
	HeadRefName string  `json:"headRefName"`
	CreatedAt   instant `json:"createdAt"`
	MergedAt    instant `json:"mergedAt"`
}

type span struct{ start, end float64 }

// number is a measured value. An integer stays an integer and a fraction keeps its decimal point,
// so the summary prints each value as expected.json records it.
type number struct {
	value   float64
	integer bool
}

func (n number) MarshalJSON() ([]byte, error) {
	return []byte(n.String()), nil
}

func (n number) String() string {
	text := strconv.FormatFloat(n.value, 'f', -1, 64)
	if !n.integer && !strings.Contains(text, ".") {
		text += ".0"
	}
	return text
}

// round4 rounds to four decimal places, a tie to the even digit.
func round4(value float64) float64 {
	rounded, _ := strconv.ParseFloat(strconv.FormatFloat(value, 'f', 4, 64), 64)
	return rounded
}

// Distribution is a population's size, its median (the mean of the middle pair for an even
// population), its nearest-rank 90th percentile, its maximum and its sum.
type Distribution struct {
	N      int    `json:"n"`
	Median number `json:"median"`
	P90    number `json:"p90"`
	Max    number `json:"max"`
	Sum    number `json:"sum"`
}

func distribution(values []float64, integers bool) (Distribution, error) {
	if len(values) == 0 {
		return Distribution{}, errors.New("UNKNOWN: measurement enumerated nothing")
	}
	sorted := slices.Sorted(slices.Values(values))
	n := len(sorted)
	median := number{value: sorted[n/2], integer: integers}
	if n%2 == 0 {
		median = number{value: (sorted[n/2-1] + sorted[n/2]) / 2}
	}
	sum := 0.0
	for _, value := range sorted {
		sum += value
	}
	measure := func(value float64) number { return number{value: round4(value), integer: integers} }
	return Distribution{
		N:      n,
		Median: number{value: round4(median.value), integer: median.integer},
		P90:    measure(sorted[int(math.Ceil(0.9*float64(n)))-1]),
		Max:    measure(sorted[n-1]),
		Sum:    measure(sum),
	}, nil
}

// compare fails at the first value of expected that actual does not hold, naming its path.
func compare(expected, actual any, prefix string) error {
	want, wantObject := expected.(object)
	got, gotObject := actual.(object)
	if wantObject && gotObject {
		if !sameKeys(want, got) {
			return fmt.Errorf("%s: measurement keys changed", prefix)
		}
		for _, f := range want {
			value, _ := got.get(f.key)
			if err := compare(f.value, value, strings.TrimLeft(prefix+"."+f.key, ".")); err != nil {
				return err
			}
		}
		return nil
	}
	if !equalTree(expected, actual) {
		return fmt.Errorf("%s: expected %s, got %s", prefix, show(expected), show(actual))
	}
	return nil
}

func sameKeys(a, b object) bool {
	keys := func(o object) []string {
		names := make([]string, len(o))
		for i, f := range o {
			names[i] = f.key
		}
		slices.Sort(names)
		return names
	}
	return slices.Equal(keys(a), keys(b))
}

func equalTree(a, b any) bool {
	switch a := a.(type) {
	case object:
		b, ok := b.(object)
		if !ok || !sameKeys(a, b) {
			return false
		}
		for _, f := range a {
			value, _ := b.get(f.key)
			if !equalTree(f.value, value) {
				return false
			}
		}
		return true
	case []any:
		b, ok := b.([]any)
		return ok && slices.EqualFunc(a, b, equalTree)
	}
	return a == b
}

func show(value any) string {
	text, err := capturedJSON(value, "")
	if err != nil {
		return fmt.Sprint(value)
	}
	return string(text)
}

// mainIntervals is the half-open intervals of the window during which pr stood open on main,
// replaying its historical base changes, closes and reopens up to the window's end: a later event
// changes no interval of the window, so a later gap in its base history is not read.
func mainIntervals(pr history) ([]span, error) {
	events := slices.Clone(pr.Events)
	slices.SortStableFunc(events, func(a, b event) int { return strings.Compare(a.CreatedAt.text, b.CreatedAt.text) })
	var lifecycle, changes []event
	for _, e := range events {
		switch e.Typename {
		case "ClosedEvent", "MergedEvent", "ReopenedEvent":
			lifecycle = append(lifecycle, e)
		}
		if _, _, ok := e.baseChange(); ok {
			changes = append(changes, e)
		}
	}
	if n := len(lifecycle); n > 0 && lifecycle[n-1].Typename != "ReopenedEvent" && lifecycle[n-1].CreatedAt.at <= windowStart {
		// Closed before the window, with no later reopen: its old base is irrelevant.
		return nil, nil
	}
	base := pr.BaseRefName
	if len(changes) > 0 {
		base, _, _ = changes[0].baseChange()
	}
	if base == "" {
		return nil, fmt.Errorf("UNKNOWN: #%d has no readable base", pr.Number)
	}
	opened, cursor := true, pr.CreatedAt.at
	var spans []span
	for _, e := range events {
		at := e.CreatedAt.at
		if opened && base == "main" && max(cursor, windowStart) < min(at, windowEnd) {
			spans = append(spans, span{max(cursor, windowStart), min(at, windowEnd)})
		}
		if at >= windowEnd {
			return spans, nil
		}
		if from, to, ok := e.baseChange(); ok {
			if base != from {
				return nil, fmt.Errorf("UNKNOWN: #%d has discontinuous base history", pr.Number)
			}
			base = to
		}
		switch e.Typename {
		case "ClosedEvent", "MergedEvent":
			opened = false
		case "ReopenedEvent":
			opened = true
		}
		cursor = at
	}
	if opened && base == "main" && max(cursor, windowStart) < windowEnd {
		spans = append(spans, span{max(cursor, windowStart), windowEnd})
	}
	return spans, nil
}

// mainPushTimes is the distinct merge times of the merged pull requests whose base, as their
// history stood at the merge, was main.
func mainPushTimes(mergedPRs []merged, histories []history) ([]float64, error) {
	byNumber := map[int]history{}
	for _, pr := range histories {
		byNumber[pr.Number] = pr
	}
	pushes := map[float64]bool{}
	for _, m := range mergedPRs {
		pr, ok := byNumber[m.Number]
		if !ok {
			return nil, fmt.Errorf("UNKNOWN: merged #%d has no captured history", m.Number)
		}
		var changes []event
		for _, e := range pr.Events {
			if _, _, ok := e.baseChange(); ok {
				changes = append(changes, e)
			}
		}
		slices.SortStableFunc(changes, func(a, b event) int { return strings.Compare(a.CreatedAt.text, b.CreatedAt.text) })
		base := pr.BaseRefName
		if len(changes) > 0 {
			base, _, _ = changes[0].baseChange()
		}
		for _, e := range changes {
			if e.CreatedAt.text <= m.MergedAt.text {
				_, base, _ = e.baseChange()
			}
		}
		if base == "main" {
			pushes[m.MergedAt.at] = true
		}
	}
	return slices.Sorted(maps.Keys(pushes)), nil
}

var stepTime = regexp.MustCompile(`\d{4}-\d\d-\d\dT[0-9:.]+Z`)

// Phases is the phase sample: how many steps each phase ran with a pull request open in the window.
type Phases struct {
	SamplePRs      int            `json:"sample_prs"`
	Instances      map[string]int `json:"instances"`
	PerPRInstances object         `json:"per_pr_instances"`
	Sequences      object         `json:"sequences"`
}

func phaseMeasurements(directory string) (Phases, error) {
	var metadata map[string]struct {
		CreatedAt instant `json:"createdAt"`
	}
	if err := readJSON(filepath.Join(directory, "phase-prs.json"), &metadata); err != nil {
		return Phases{}, err
	}
	phases := Phases{SamplePRs: len(phasePRs), Instances: map[string]int{}, PerPRInstances: object{}, Sequences: object{}}
	for _, sample := range phasePRs {
		opened, ok := metadata[strconv.Itoa(sample.number)]
		if !ok {
			return Phases{}, fmt.Errorf("UNKNOWN: phase-prs.json has no #%d", sample.number)
		}
		raw, err := os.ReadFile(filepath.Join(directory, sample.issue+".steps"))
		if err != nil {
			return Phases{}, err
		}
		declared := regexp.MustCompile(`^` + regexp.QuoteMeta(sample.issue) + `: (\d+) steps`).FindStringSubmatch(string(raw))
		lines := splitLines(string(raw))
		if len(lines) > 0 {
			lines = lines[1:]
		}
		records := 0
		sequence := []string{}
		for _, line := range lines {
			times := stepTime.FindAllString(line, -1)
			if len(times) == 0 {
				continue
			}
			records++
			start, err := timestamp(times[0])
			if err != nil {
				return Phases{}, err
			}
			end := windowEnd
			if len(times) > 1 {
				if end, err = timestamp(times[1]); err != nil {
					return Phases{}, err
				}
			}
			if max(start, windowStart, opened.CreatedAt.at) >= min(end, windowEnd) {
				continue
			}
			fields := strings.Fields(line)
			var phase string
			switch {
			case len(fields) > 2 && (fields[2] == "retro" || fields[2] == "merge"):
				phase = fields[2]
			case len(fields) > 4 && fields[3] == "acceptance" && fields[4] == "review":
				phase = "acceptance review"
			case len(fields) > 4:
				phase = fields[4]
			default:
				return Phases{}, fmt.Errorf("UNKNOWN: %s has a step record with no phase: %s", sample.issue, line)
			}
			phases.Instances[phase]++
			sequence = append(sequence, phase)
		}
		declaredCount := -1
		if declared != nil {
			declaredCount, _ = strconv.Atoi(declared[1])
		}
		if records != declaredCount || len(sequence) == 0 {
			return Phases{}, fmt.Errorf("UNKNOWN: %s step enumeration incomplete (%d records)", sample.issue, records)
		}
		phases.PerPRInstances = append(phases.PerPRInstances, field{key: sample.issue, value: len(sequence)})
		phases.Sequences = append(phases.Sequences, field{key: sample.issue, value: sequence})
	}
	return phases, nil
}

// Concurrency is how many pull requests stood open on main at once in the window.
type Concurrency struct {
	Population int          `json:"population"`
	Hourly     Distribution `json:"hourly"`
	Peak       int          `json:"peak"`
}

// Summary is every measurement the README's rates table and expected.json record.
type Summary struct {
	Window              [2]string    `json:"window"`
	MergedPRs           int          `json:"merged_prs"`
	LegionMergedPRs     int          `json:"legion_merged_prs"`
	MainPushes          int          `json:"main_pushes"`
	MainPushesPerHour   Distribution `json:"main_pushes_per_hour"`
	MainPushGapsMinutes Distribution `json:"main_push_gaps_minutes"`
	LegionLifetimeHours Distribution `json:"legion_lifetime_hours"`
	HeadPushes          Distribution `json:"head_pushes"`
	HeadPushesWhileOpen Distribution `json:"head_pushes_while_open"`
	MainConcurrency     Concurrency  `json:"main_concurrency"`
	Phases              Phases       `json:"phases"`
}

// readTable reads a tab-separated file whose first line names its columns, one map a row.
func readTable(path string) ([]map[string]string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	reader := csv.NewReader(bytes.NewReader(raw))
	reader.Comma, reader.LazyQuotes, reader.FieldsPerRecord = '\t', true, -1
	records, err := reader.ReadAll()
	if err != nil || len(records) == 0 {
		return nil, err
	}
	header := records[0]
	rows := make([]map[string]string, 0, len(records)-1)
	for _, record := range records[1:] {
		row := map[string]string{}
		for i, value := range record {
			if i < len(header) {
				row[header[i]] = value
			}
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func column(rows []map[string]string, name string) ([]float64, error) {
	values := make([]float64, len(rows))
	for i, row := range rows {
		value, err := strconv.Atoi(row[name])
		if err != nil {
			return nil, fmt.Errorf("head-pushes.tsv: %s %q: %w", name, row[name], err)
		}
		values[i] = float64(value)
	}
	return values, nil
}

func readJSON(path string, into any) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, into); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// Summarize measures the captures in directory (merged.json, concurrency.json, head-pushes.tsv,
// phase-prs.json and the four .steps histories). An empty, capped or partly unread population is
// UNKNOWN and an error.
func Summarize(directory string) (Summary, error) {
	var mergedPRs []merged
	if err := readJSON(filepath.Join(directory, "merged.json"), &mergedPRs); err != nil {
		return Summary{}, err
	}
	if len(mergedPRs) == 0 || slices.ContainsFunc(mergedPRs, func(pr merged) bool { return !inWindow(pr.MergedAt.at) }) {
		return Summary{}, errors.New("UNKNOWN: merged cohort is empty or outside the fixed window")
	}
	var legion []merged
	for _, pr := range mergedPRs {
		if strings.HasPrefix(pr.HeadRefName, "legion/") {
			legion = append(legion, pr)
		}
	}
	var histories []history
	if err := readJSON(filepath.Join(directory, "concurrency.json"), &histories); err != nil {
		return Summary{}, err
	}
	pushes, err := mainPushTimes(mergedPRs, histories)
	if err != nil {
		return Summary{}, err
	}
	hourly := make([]float64, hours)
	for h := range hours {
		from, to := windowStart+float64(h*3600), windowStart+float64((h+1)*3600)
		for _, at := range pushes {
			if from <= at && at < to {
				hourly[h]++
			}
		}
	}
	if len(histories) == 0 {
		return Summary{}, errors.New("UNKNOWN: concurrent PR population is empty")
	}
	changes, spansByPR := map[float64]int{}, map[int][]span{}
	for _, pr := range histories {
		spans, err := mainIntervals(pr)
		if err != nil {
			return Summary{}, err
		}
		spansByPR[pr.Number] = spans
		for _, s := range spans {
			changes[s.start]++
			changes[s.end]--
		}
	}
	count, peak := 0, 0
	for _, at := range slices.Sorted(maps.Keys(changes)) {
		count += changes[at]
		peak = max(peak, count)
	}
	population := 0
	for _, spans := range spansByPR {
		if len(spans) > 0 {
			population++
		}
	}
	samples := make([]float64, hours)
	for h := range hours {
		at := windowStart + float64(h*3600)
		for _, spans := range spansByPR {
			if slices.ContainsFunc(spans, func(s span) bool { return s.start <= at && at < s.end }) {
				samples[h]++
			}
		}
	}
	rows, err := readTable(filepath.Join(directory, "head-pushes.tsv"))
	if err != nil {
		return Summary{}, err
	}
	rowNumbers, legionNumbers := map[int]bool{}, map[int]bool{}
	numbers, err := column(rows, "number")
	if err != nil {
		return Summary{}, err
	}
	for _, n := range numbers {
		rowNumbers[int(n)] = true
	}
	for _, pr := range legion {
		legionNumbers[pr.Number] = true
	}
	if !maps.Equal(rowNumbers, legionNumbers) {
		return Summary{}, errors.New("UNKNOWN: head-push cohort differs from merged Legion cohort")
	}
	// The status comes first: an UNKNOWN row has no count, and is reported as unread.
	for _, row := range rows {
		if row["status"] != "OK" {
			return Summary{}, errors.New("UNKNOWN: head-push population has unread or empty rows")
		}
		pushes, err := strconv.Atoi(row["pushes"])
		if err != nil {
			return Summary{}, fmt.Errorf("head-pushes.tsv: pushes %q: %w", row["pushes"], err)
		}
		if pushes == 0 {
			return Summary{}, errors.New("UNKNOWN: head-push population has unread or empty rows")
		}
	}
	gaps := make([]float64, 0, len(pushes))
	for i := 1; i < len(pushes); i++ {
		gaps = append(gaps, (pushes[i]-pushes[i-1])/60)
	}
	lifetimes := make([]float64, len(legion))
	for i, pr := range legion {
		lifetimes[i] = (pr.MergedAt.at - pr.CreatedAt.at) / 3600
	}
	headPushes, err := column(rows, "pushes")
	if err != nil {
		return Summary{}, err
	}
	whileOpen, err := column(rows, "pushes_while_open")
	if err != nil {
		return Summary{}, err
	}
	summary := Summary{Window: [2]string{startText, endText}, MergedPRs: len(mergedPRs), LegionMergedPRs: len(legion),
		MainPushes: len(pushes), MainConcurrency: Concurrency{Population: population, Peak: peak}}
	for _, measured := range []struct {
		into     *Distribution
		values   []float64
		integers bool
	}{
		{&summary.MainPushesPerHour, hourly, true},
		{&summary.MainPushGapsMinutes, gaps, false},
		{&summary.LegionLifetimeHours, lifetimes, false},
		{&summary.HeadPushes, headPushes, true},
		{&summary.HeadPushesWhileOpen, whileOpen, true},
		{&summary.MainConcurrency.Hourly, samples, true},
	} {
		if *measured.into, err = distribution(measured.values, measured.integers); err != nil {
			return Summary{}, err
		}
	}
	if summary.Phases, err = phaseMeasurements(directory); err != nil {
		return Summary{}, err
	}
	return summary, nil
}

// Check measures the captures in data and compares every measurement with expected, a JSON file
// of the same shape, failing at the first changed number or sequence.
func Check(data, expected string) (Summary, error) {
	summary, err := Summarize(data)
	if err != nil {
		return Summary{}, err
	}
	raw, err := os.ReadFile(expected)
	if err != nil {
		return Summary{}, err
	}
	want, err := decodeTree(raw)
	if err != nil {
		return Summary{}, fmt.Errorf("%s: %w", expected, err)
	}
	got, err := summary.tree()
	if err != nil {
		return Summary{}, err
	}
	return summary, compare(want, got, "")
}

// tree is the summary as decodeTree reads JSON, the shape compare and the README check walk.
func (s Summary) tree() (object, error) {
	raw, err := json.Marshal(s)
	if err != nil {
		return nil, err
	}
	tree, err := decodeTree(raw)
	if err != nil {
		return nil, err
	}
	return tree.(object), nil
}
