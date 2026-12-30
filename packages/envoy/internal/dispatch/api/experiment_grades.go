package api

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

const (
	experimentGraded           = "graded"
	experimentGradeEvidenceOK  = "ok"
	experimentListingComplete  = "complete"
	experimentGradesBeforeDays = 7
)

const experimentGradesNoMeasure = "the scoped grade read lists no measure of the experiment in the window: the experiment's " +
	"saved attempt, its registration, its attribution or its listing is missing, so its grades are unknown, not none"

type experimentGradeTotalsRead struct {
	Points    *float64 `json:"points"`
	Functions *float64 `json:"functions"`
	Proofs    *float64 `json:"proofs"`
	Links     *float64 `json:"links"`
}

type experimentGradeRunRead struct {
	RepositoryID   *uint64                   `json:"repository_id"`
	Repo           *string                   `json:"repo"`
	Branch         *string                   `json:"branch"`
	Commit         *string                   `json:"commit"`
	ReleaseSlug    *string                   `json:"release_slug"`
	ReleaseCommit  *string                   `json:"release_commit"`
	RunID          *string                   `json:"run_id"`
	RunAttempt     *uint64                   `json:"run_attempt"`
	PushedAt       *time.Time                `json:"pushed_at"`
	GradedAt       *time.Time                `json:"graded_at"`
	LoadedAt       *time.Time                `json:"loaded_at"`
	State          *string                   `json:"state"`
	Reason         *string                   `json:"reason"`
	DecisionURL    *string                   `json:"decision_url"`
	BuildFunctions *float64                  `json:"build_functions"`
	BuildProofs    *float64                  `json:"build_proofs"`
	BuildLinks     *float64                  `json:"build_links"`
	Points         *float64                  `json:"points"`
	Totals         experimentGradeTotalsRead `json:"totals"`
}

type experimentGradeCoverageRead struct {
	CoveredFrom  *time.Time `json:"covered_from"`
	CoveredUntil *time.Time `json:"covered_until"`
	ListedAt     *time.Time `json:"listed_at"`
	State        *string    `json:"state"`
	Reason       *string    `json:"reason"`
}

type experimentGradeAddedRead struct {
	BuildFunctions *float64  `json:"build_functions"`
	Points         *float64  `json:"points"`
	From           time.Time `json:"from"`
	Through        time.Time `json:"through"`
	CoversWindow   bool      `json:"covers_window"`
}

type experimentGradeMeasureRead struct {
	Measure  string                        `json:"measure"`
	Coverage []experimentGradeCoverageRead `json:"coverage" nullable:"false"`
	Before   *experimentGradeRunRead       `json:"before"`
	Runs     []experimentGradeRunRead      `json:"runs"`
	Added    *experimentGradeAddedRead     `json:"added"`
	Reason   *string                       `json:"reason"`
}

type experimentGradesRead struct {
	Measures []experimentGradeMeasureRead `json:"measures" nullable:"false"`
	Reason   *string                      `json:"reason"`
}

func experimentGradesUnknown(reason string) experimentGradesRead {
	return experimentGradesRead{Measures: []experimentGradeMeasureRead{}, Reason: new(reason)}
}

// experimentGradeCount is the grader's checked count key of fact when the evidence named evidence
// is ok, or nil beside the reason.
func experimentGradeCount(fact telemetry.ExperimentGradeFact, key, evidence, what string) (*float64, string) {
	switch status, held := fact.Evidence[evidence]; {
	case !held:
		return nil, "the grade gives no " + evidence + " evidence, so its " + what + " are unknown"
	case status != experimentGradeEvidenceOK:
		return nil, fmt.Sprintf("the grade's %s evidence is %q, not ok, so its %s are unknown", evidence, status, what)
	}
	if count := fact.Checked[key]; count != nil {
		return count, ""
	}
	return nil, "the grade's checked counts lack " + key
}

// experimentGradeRunOf is one graded run as the answer gives it. Every field other than a count
// is the scoped read's, null included. Its counts are known only when its state is graded and the
// grade did not fail: the build counts are checked['built.*'] with the build evidence ok, the
// points are checked.points with the collector evidence ok, and the totals are the denominators;
// every other count is null, and the run's reason keeps the store's reason and says why each
// count is null.
func experimentGradeRunOf(fact telemetry.ExperimentGradeFact) experimentGradeRunRead {
	run := experimentGradeRunRead{
		RepositoryID: fact.RepositoryID, Repo: fact.Repo, Branch: fact.Branch, Commit: fact.Commit, ReleaseSlug: fact.ReleaseSlug,
		ReleaseCommit: fact.ReleaseCommit, RunID: fact.RunID, RunAttempt: fact.RunAttempt, PushedAt: fact.PushedAt,
		GradedAt: fact.GradedAt, LoadedAt: fact.LoadedAt, State: fact.State, DecisionURL: fact.DecisionURL,
	}
	var reasons []string
	if core.Deref(fact.Reason) != "" {
		reasons = append(reasons, *fact.Reason)
	}
	switch state := core.Deref(fact.State); {
	case state != experimentGraded:
		reasons = append(reasons, fmt.Sprintf("a run in the state %q supplies no counts", state))
	case fact.GradeFailed == nil:
		reasons = append(reasons, "whether the grade failed is not known, so its counts are unknown")
	case *fact.GradeFailed:
		reasons = append(reasons, "the grade failed, so its counts are unknown")
	default:
		var why string
		build := []struct {
			key  string
			into **float64
		}{{"built.functions", &run.BuildFunctions}, {"built.proofs", &run.BuildProofs}, {"built.links", &run.BuildLinks}}
		for _, count := range build {
			if *count.into, why = experimentGradeCount(fact, count.key, "build", "build counts"); why != "" && !slices.Contains(reasons, why) {
				reasons = append(reasons, why)
			}
		}
		if run.Points, why = experimentGradeCount(fact, "points", "collector", "points"); why != "" {
			reasons = append(reasons, why)
		}
		run.Totals = experimentGradeTotalsRead{
			Points: fact.Totals["points"], Functions: fact.Totals["functions"], Proofs: fact.Totals["proofs"], Links: fact.Totals["links"],
		}
		for _, key := range []string{"points", "functions", "proofs", "links"} {
			if fact.Totals[key] == nil {
				reasons = append(reasons, "the grade's totals lack "+key)
			}
		}
	}
	if len(reasons) > 0 {
		run.Reason = new(strings.Join(reasons, "; "))
	}
	return run
}

// experimentGradeRunCompare orders runs as the window places them: by push time, then by grading
// time, workflow run and attempt, an unknown time first.
func experimentGradeRunCompare(left, right experimentGradeRunRead) int {
	return cmp.Or(experimentTimeCompare(left.PushedAt, right.PushedAt), experimentTimeCompare(left.GradedAt, right.GradedAt),
		strings.Compare(core.Deref(left.RunID), core.Deref(right.RunID)), experimentNumberCompare(left.RunAttempt, right.RunAttempt))
}

// experimentGradeListing reads one measure's rows of a grade read over [from, to), answered in
// pieces: its coverage rows, each listed once, its runs whose push time is in [from, to), in the
// window's order, and why its listing does not prove every run of the period, or "" when each piece
// has a coverage row of the measure and each is complete over the part of [from, to) the piece
// holds. A run with no push time cannot be placed in [from, to): it is kept from a piece inside
// [from, to), and from a piece that reaches outside it the listing proves no run.
func experimentGradeListing(read experimentGradeRead, measure string, from, to time.Time) ([]experimentGradeCoverageRead, []experimentGradeRunRead, string) {
	coverage := []experimentGradeCoverageRead{}
	runs := []experimentGradeRunRead{}
	var reasons []string
	because := func(reason string) {
		if !slices.Contains(reasons, reason) {
			reasons = append(reasons, reason)
		}
	}
	for _, answer := range read.answers {
		since, until := from, to
		if answer.since.After(since) {
			since = answer.since
		}
		if answer.until.Before(until) {
			until = answer.until
		}
		listed := false
		for _, row := range answer.facts {
			switch {
			case core.Deref(row.Measure) != measure:
			case row.Kind != "coverage" && row.PushedAt == nil:
				if answer.since.Before(from) || answer.until.After(to) {
					because("a run of the measure has no push time, so it cannot be placed in the period")
				} else {
					runs = append(runs, experimentGradeRunOf(row))
				}
			case row.Kind != "coverage":
				if !row.PushedAt.Before(from) && row.PushedAt.Before(to) {
					runs = append(runs, experimentGradeRunOf(row))
				}
			case experimentGradeListingOutside(row, from, to):
			default:
				listed = true
				listing := experimentGradeCoverageRead{
					CoveredFrom: row.CoveredFrom, CoveredUntil: row.CoveredUntil, ListedAt: row.ListedAt, State: row.State,
					Reason: row.Reason,
				}
				if !slices.ContainsFunc(coverage, func(held experimentGradeCoverageRead) bool { return experimentSameListing(held, listing) }) {
					coverage = append(coverage, listing)
				}
				if core.Deref(row.State) != experimentListingComplete || row.CoveredFrom == nil || row.CoveredFrom.After(since) ||
					row.CoveredUntil == nil || row.CoveredUntil.Before(until) {
					because(cmp.Or(core.Deref(row.Reason), "a listing of the measure's sources is not complete over the period"))
				}
			}
		}
		if !listed {
			because("no listing of the measure's sources covers the period")
		}
	}
	slices.SortStableFunc(coverage, func(left, right experimentGradeCoverageRead) int {
		return cmp.Or(experimentTimeCompare(left.CoveredFrom, right.CoveredFrom), experimentTimeCompare(left.ListedAt, right.ListedAt))
	})
	slices.SortStableFunc(runs, experimentGradeRunCompare)
	return coverage, runs, strings.Join(reasons, "; ")
}

func experimentGradeListingOutside(row telemetry.ExperimentGradeFact, from, to time.Time) bool {
	lower, upper := row.CoveredFrom, row.CoveredUntil
	if lower != nil && upper != nil && !lower.Before(*upper) {
		return false
	}
	return (upper != nil && !upper.After(from)) || (lower != nil && !lower.Before(to))
}

// experimentSameListing tells whether two coverage rows are one listing, which two pieces of a read
// both answer when its covered period reaches into both.
func experimentSameListing(left, right experimentGradeCoverageRead) bool {
	return experimentTimeCompare(left.CoveredFrom, right.CoveredFrom) == 0 && experimentTimeCompare(left.CoveredUntil, right.CoveredUntil) == 0 &&
		experimentTimeCompare(left.ListedAt, right.ListedAt) == 0 && core.Deref(left.State) == core.Deref(right.State) &&
		core.Deref(left.Reason) == core.Deref(right.Reason)
}

func experimentTimeCompare(left, right *time.Time) int {
	switch {
	case left == nil && right == nil:
		return 0
	case left == nil:
		return -1
	case right == nil:
		return 1
	}
	return left.Compare(*right)
}

// experimentGradeAnswer is one piece of a grade read: the whole hours [since, until) it asked for,
// and the rows the store answered.
type experimentGradeAnswer struct {
	since, until time.Time
	facts        []telemetry.ExperimentGradeFact
}

// experimentGradeRead holds the pieces the store answered and the reason it stopped if it refused a piece.
type experimentGradeRead struct {
	answers []experimentGradeAnswer
	reason  string
}

// facts is every row of the read's answers.
func (read experimentGradeRead) facts() []telemetry.ExperimentGradeFact {
	var facts []telemetry.ExperimentGradeFact
	for _, answer := range read.answers {
		facts = append(facts, answer.facts...)
	}
	return facts
}

// experimentGradeAttribution gives the one launch the rows of read are bound to, or why the rows
// are not the experiment id's of project alone, bound to one launch.
func experimentGradeAttribution(project, id string, read experimentGradeRead) (string, string) {
	launches := map[string]bool{}
	for _, fact := range read.facts() {
		if fact.Project != project || fact.ExperimentID != id {
			return "", "the grade read answered rows of another project or experiment than " + project + "'s " + id
		}
		if core.Deref(fact.Measure) == "" {
			return "", "the grade read answered a row with no measure"
		}
		launches[core.Deref(fact.RunKey)] = true
	}
	if len(launches) > 1 || launches[""] {
		return "", "the grade read binds the experiment " + id + " to more than one saved attempt, or to none, so no attempt's grades are read"
	}
	for launch := range launches {
		return launch, ""
	}
	return "", ""
}

func experimentByMeasure(facts []telemetry.ExperimentGradeFact) map[string][]telemetry.ExperimentGradeFact {
	byMeasure := map[string][]telemetry.ExperimentGradeFact{}
	for _, fact := range facts {
		byMeasure[*fact.Measure] = append(byMeasure[*fact.Measure], fact)
	}
	return byMeasure
}

func experimentGradedRuns(runs []experimentGradeRunRead) []experimentGradeRunRead {
	return slices.DeleteFunc(slices.Clone(runs), func(run experimentGradeRunRead) bool { return core.Deref(run.State) != experimentGraded })
}

// experimentGradeChange is the signed change of one count from the run first to the run last,
// or nil beside why, naming the member of added it fills.
func experimentGradeChange(member string, first, last *float64) (*float64, string) {
	if first == nil || last == nil {
		return nil, "added." + member + " is unknown: the count is unknown at the first or the last run of the change"
	}
	return new(*last - *first), ""
}

// experimentGradeAddedOf is a measure's added change: the signed difference of each count from
// the first run to the last, never a sum of increases. The last run is the window's newest graded
// run. The first is before, when there is one; otherwise it is the window's oldest graded run, and
// the change does not cover the window. With no graded run in the window, or with no before and
// fewer than two graded runs, it is nil beside why. Each count is nil on its own when it is unknown
// at either run, and the reasons name each such member; no other run stands in.
func experimentGradeAddedOf(before *experimentGradeRunRead, runs []experimentGradeRunRead) (*experimentGradeAddedRead, []string) {
	graded := experimentGradedRuns(runs)
	switch {
	case len(graded) == 0:
		return nil, []string{"added is unknown: no graded run in the window"}
	case before == nil && len(graded) < 2:
		return nil, []string{"added is unknown: with no graded run before the window, the window has fewer than two graded runs"}
	}
	first, last := before, &graded[len(graded)-1]
	if first == nil {
		first = &graded[0]
	}
	if first.PushedAt == nil || last.PushedAt == nil {
		return nil, []string{"added is unknown: the push time of its first or last run is not known"}
	}
	added := &experimentGradeAddedRead{From: *first.PushedAt, Through: *last.PushedAt, CoversWindow: before != nil}
	var reasons []string
	var why string
	if added.BuildFunctions, why = experimentGradeChange("build_functions", first.BuildFunctions, last.BuildFunctions); why != "" {
		reasons = append(reasons, why)
	}
	if added.Points, why = experimentGradeChange("points", first.Points, last.Points); why != "" {
		reasons = append(reasons, why)
	}
	return added, reasons
}

// experimentGradeBefore is a measure's newest graded run in a complete listing of the seven days
// before the window, or nil beside why.
func experimentGradeBefore(launch string, before experimentGradeRead, beforeLaunch, measure string, from time.Time) (*experimentGradeRunRead, string) {
	const days = "the grade read of the seven days before the window"
	switch {
	case before.reason != "":
		return nil, days + ": " + before.reason
	case beforeLaunch != launch:
		return nil, days + " binds the experiment to another saved attempt than the window's"
	}
	rows := experimentByMeasure(before.facts())[measure]
	if len(rows) == 0 {
		return nil, days + " lists no source of the measure"
	}
	_, runs, gap := experimentGradeListing(before, measure, from.Add(-experimentGradesBeforeDays*24*time.Hour), from)
	if gap != "" {
		return nil, days + ": " + gap
	}
	graded := experimentGradedRuns(runs)
	if len(graded) == 0 {
		return nil, "no graded run in the seven days before the window"
	}
	return &graded[len(graded)-1], ""
}

// experimentGradesOf is the experiment id's grades over [from, to): window is the grade read of the
// window and before the read of the seven days before it, each answered in the pieces of the whole
// hours that cover its interval and kept to the runs pushed inside that interval. Each measure is
// its own item, never summed with another. A measure's runs are known only when its listing of the
// window is complete in every piece; before is its newest graded run in a complete listing of the
// seven days before; added is the signed change from before, or else from the window's oldest
// graded run, to the window's newest.
func experimentGradesOf(project, id string, window, before experimentGradeRead, from, to time.Time) experimentGradesRead {
	if window.reason != "" {
		return experimentGradesUnknown(window.reason)
	}
	launch, unattributed := experimentGradeAttribution(project, id, window)
	if unattributed != "" {
		return experimentGradesUnknown(unattributed)
	}
	if len(window.facts()) == 0 {
		return experimentGradesUnknown(experimentGradesNoMeasure)
	}
	beforeLaunch, beforeUnattributed := launch, ""
	if before.reason == "" {
		beforeLaunch, beforeUnattributed = experimentGradeAttribution(project, id, before)
		if len(before.facts()) == 0 {
			beforeLaunch = launch
		}
	}
	if beforeUnattributed != "" {
		before = experimentGradeRead{reason: beforeUnattributed}
	}
	windowRows := experimentByMeasure(window.facts())
	grades := experimentGradesRead{Measures: []experimentGradeMeasureRead{}}
	for _, measure := range slices.Sorted(maps.Keys(windowRows)) {
		coverage, runs, gap := experimentGradeListing(window, measure, from, to)
		item := experimentGradeMeasureRead{Measure: measure, Coverage: coverage, Runs: runs}
		var reasons []string
		var missing string
		if item.Before, missing = experimentGradeBefore(launch, before, beforeLaunch, measure, from); missing != "" {
			reasons = append(reasons, "before is unknown: "+missing)
		}
		if gap != "" {
			item.Runs = nil
			reasons = append(reasons, "runs and added are unknown: "+gap)
		} else {
			var why []string
			item.Added, why = experimentGradeAddedOf(item.Before, item.Runs)
			reasons = append(reasons, why...)
		}
		if len(reasons) > 0 {
			item.Reason = new(strings.Join(reasons, "; "))
		}
		grades.Measures = append(grades.Measures, item)
	}
	return grades
}

func experimentGradeReadReason(err error) string {
	for _, code := range []int{46, 60} {
		if telemetry.IsCode(err, code) {
			return fmt.Sprintf("the store does not hold the scoped grade read %s (ClickHouse code %d)",
				telemetry.ExperimentGradeFactsRead, code)
		}
	}
	if telemetry.IsCode(err, 497) {
		return "the store refuses Dispatch's reader the scoped grade read " + telemetry.ExperimentGradeFactsRead + " (ClickHouse code 497)"
	}
	return "the store's scoped grade read failed: " + err.Error()
}

func experimentGradesListedAt(grades experimentGradesRead) time.Time {
	var newest time.Time
	for _, measure := range grades.Measures {
		for _, listing := range measure.Coverage {
			if listing.ListedAt != nil && listing.ListedAt.After(newest) {
				newest = *listing.ListedAt
			}
		}
	}
	return newest
}

func experimentGradeReadListedAt(project, id string, read experimentGradeRead, from, to time.Time) time.Time {
	if _, reason := experimentGradeAttribution(project, id, read); reason != "" {
		return time.Time{}
	}
	var newest time.Time
	for _, row := range read.facts() {
		if row.Kind == "coverage" && row.ListedAt != nil && row.ListedAt.After(newest) &&
			!experimentGradeListingOutside(row, from, to) {
			newest = *row.ListedAt
		}
	}
	return newest
}

func (s *server) experimentGradesRead(ctx context.Context, project, id string, from, to time.Time,
	authorize func() error,
) (experimentGradesRead, experimentSourceRead, error) {
	if s.Telemetry == nil {
		note := core.TelemetryStatusOf(nil, nil).Note
		return experimentGradesUnknown(*note), experimentSourceRead{Reason: note}, nil
	}
	observed := s.Clock().Now().UTC()
	read := func(from, to time.Time) (experimentGradeRead, error) {
		var answers []experimentGradeAnswer
		for _, piece := range experimentCoveringPieces(from, to) {
			if err := authorize(); err != nil {
				return experimentGradeRead{}, err
			}
			facts, err := s.Telemetry.ExperimentGradeFacts(ctx, project, id, piece.since, piece.until)
			if err != nil {
				return experimentGradeRead{answers: answers, reason: experimentGradeReadReason(err)}, nil
			}
			answers = append(answers, experimentGradeAnswer{since: piece.since, until: piece.until, facts: facts})
		}
		return experimentGradeRead{answers: answers}, nil
	}
	window, err := read(from, to)
	if err != nil {
		return experimentGradesRead{}, experimentSourceRead{}, err
	}
	before, err := read(from.Add(-experimentGradesBeforeDays*24*time.Hour), from)
	if err != nil {
		return experimentGradesRead{}, experimentSourceRead{}, err
	}
	grades := experimentGradesOf(project, id, window, before, from, to)
	listed := experimentGradesListedAt(grades)
	if window.reason != "" {
		listed = experimentGradeReadListedAt(project, id, window, from, to)
	}
	source := experimentSourceRead{
		ObservedAt: &observed, Version: experimentPublication(listed), PublishedAt: experimentPublishedAt(listed), Reason: grades.Reason,
	}
	if source.PublishedAt == nil && source.Reason == nil {
		source.Reason = new("the grade listings give no publication time for the window")
	}
	return grades, source, nil
}
