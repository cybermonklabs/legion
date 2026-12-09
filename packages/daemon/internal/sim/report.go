package sim

import (
	"fmt"
	"maps"
	"math"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// This file holds a run's whole output: what it ran, what it rested on, and each measure of the
// spec's R4 over the seeds it ran (R3, R4).

// Scenario is what a run gives the work of an issue the record never started in the window
// (R2, assumption 8).
type Scenario string

const (
	// ScenarioNone keeps such an issue out of the run: it never starts, and the output counts
	// the issues the record never started apart (Scorecard.NeverStarted).
	ScenarioNone Scenario = "none"
	// ScenarioDrawn gives it the work of a started issue of the window, drawn by the seed.
	ScenarioDrawn Scenario = "drawn"
	// ScenarioDrawnDone gives it the work of an issue of the window that finished.
	ScenarioDrawnDone Scenario = "drawn-done"
)

// Scenarios is every scenario a caller can name, in the order `legion-sim run` lists them.
var Scenarios = []Scenario{ScenarioNone, ScenarioDrawn, ScenarioDrawnDone}

// ScenarioNamed is the scenario value names, and the refusal of a word that names none; no name
// is the scenario none.
func ScenarioNamed(name string) (Scenario, error) {
	if name == "" {
		return ScenarioNone, nil
	}
	if slices.Contains(Scenarios, Scenario(name)) {
		return Scenario(name), nil
	}
	return "", fmt.Errorf("the scenario %q names none of %s", name, list(Scenarios))
}

// RuleUsed is one rule a run took: its kind, the rule's own name and the parameters the name
// the caller gave carried.
type RuleUsed struct {
	Kind   Kind              `json:"kind"`
	Rule   string            `json:"rule"`
	Params map[string]string `json:"params,omitempty"`
}

// Distribution is one distribution a run drew a length from: what it drew, where the lengths
// came from, and how many draws it made.
type Distribution struct {
	Name  string `json:"name"`
	From  string `json:"from"`
	Draws int    `json:"draws"`
}

// QueueSettingsUsed is one stretch of the merge queue settings of one base branch of a
// repository a run ran under, with the source the window gives them: "history", the ruleset's
// own history, or "taken", the settings read at the collection where GitHub refused that
// history (assumption 23).
type QueueSettingsUsed struct {
	Repo             string             `json:"repo"`
	Branch           string             `json:"branch,omitempty"`
	From             time.Time          `json:"from,omitzero"`
	Source           string             `json:"source"`
	Params           window.QueueParams `json:"params"`
	ReadAt           time.Time          `json:"readAt,omitzero"`
	MostGroupsAtOnce int                `json:"mostGroupsAtOnce,omitempty"`
}

// RecordedChoice is one choice of the rule's own record that the loop does not act on: the
// field of the rule and the value it holds. The run plays the moves the record shows, so each
// of these says which choice that record was written under, and a later step acts on it.
type RecordedChoice struct {
	Choice string `json:"choice"`
	Value  string `json:"value"`
}

// Summary is one measure over the seeds of a run: its mean, its 95% interval — the 2.5th to the
// 97.5th percentile of the seeds' own values — and the standard error of the mean.
type Summary struct {
	Measure       string  `json:"measure"`
	Mean          float64 `json:"mean"`
	Low           float64 `json:"low"`
	High          float64 `json:"high"`
	StandardError float64 `json:"standardError"`
}

// Report is a run's whole output: the run of its first seed, the rules it took with their
// parameters, the seeds it ran, the scenario and the slowdown factor it ran under, the
// assumptions of R3 its measures rest on by number, each distribution it drew a length from,
// each queue's settings with their source, the removals whose cause the reader's classifier
// gave, the choices of the rule's own record the loop does not act on, and each measure of R4
// over the seeds.
type Report struct {
	Result
	Picked      []RuleUsed `json:"picked"`
	Seeds       []uint64   `json:"seeds"`
	Scenario    Scenario   `json:"scenario"`
	Slowdown    float64    `json:"slowdown"`
	Assumptions []int      `json:"assumptions"`
	// Distributions is each distribution a length was drawn from over every seed of the run,
	// which stands in place of the first seed's own (Result.Distributions).
	Distributions      []Distribution      `json:"distributions"`
	QueueSettings      []QueueSettingsUsed `json:"queueSettings,omitempty"`
	ClassifiedRemovals int                 `json:"classifiedRemovals"`
	RecordedChoices    []RecordedChoice    `json:"recordedChoices,omitempty"`
	Measures           []Summary           `json:"measures"`
	// Scorecards is the scorecard of each seed, in the order of Seeds, and ConflictPhases
	// the conflicts each of those seeds decided, by the phase the issue stood in.
	Scorecards     []Scorecard      `json:"scorecards,omitempty"`
	ConflictPhases []ConflictCounts `json:"conflictPhases,omitempty"`
}

// RunSeeds runs w once for each seed opts names and answers the whole output: the run of the
// first seed with each measure of R4 over all of them. A run with no seed of its own runs the
// one seed Options.Seed gives.
// Incomplete input required by any run returns an error and no numeric report.
func RunSeeds(w window.Window, opts Options) (Report, error) {
	seeds := slices.Clone(opts.Seeds)
	if len(seeds) == 0 {
		seeds = []uint64{opts.Seed}
	}
	scenario, err := ScenarioNamed(string(opts.Scenario))
	if err != nil {
		return Report{}, fmt.Errorf("sim: %w", err)
	}
	slowdown, err := slowdownOf(opts)
	if err != nil {
		return Report{}, err
	}
	registry := opts.registry()
	report := Report{
		Seeds:              seeds,
		Scenario:           scenario,
		Slowdown:           slowdown,
		QueueSettings:      queueSettingsUsed(w),
		ClassifiedRemovals: ClassifiedRemovals(w),
	}
	for _, each := range []struct {
		kind Kind
		name string
	}{{Admission, opts.Admission}, {Merge, opts.Merge}, {Priority, opts.Priority}} {
		used, err := ruleUsed(registry, each.kind, each.name)
		if err != nil {
			return Report{}, fmt.Errorf("sim: %w", err)
		}
		report.Picked = append(report.Picked, used)
	}
	admission, err := Pick[AdmissionRule](registry, Admission, opts.Admission)
	if err != nil {
		return Report{}, fmt.Errorf("sim: %w", err)
	}
	// Refuse missing native promotion history before fitting the window for any seed.
	if err := admissionInputError(w, admission); err != nil {
		return Report{}, err
	}
	runContext := AssumptionContext{Drawn: opts.Lengths != nil, Load: opts.Load != nil}
	if rule, own := admission.(slotRule); own {
		report.RecordedChoices = rule.recordedChoices()
		runContext.Binds = rule.bindsPastReview
		runContext.MovesBack = rule.conflict == conflictMovesBack || rule.conflict == conflictChecksRed
	}

	// The window's own conflict model and loops are fitted, and its flights read, once for
	// every seed: each reads the window alone, so each seed would read the same (fitWindow).
	fitted := fitWindow(w, opts)
	opts.Scenario, opts.fitted = scenario, &fitted
	first, runs, recordedMerge, err := runEach(w, opts, seeds)
	if err != nil {
		return Report{}, err
	}
	// The merge rule the first seed's run built decides, not its name: a caller's registry may
	// give "recorded" to a rule of its own, and the recorded rule a name of its own (assumption 36).
	runContext.RecordedMerge = recordedMerge
	report.Assumptions = AssumptionsOf(w, runContext)
	report.Result = first
	drawn := map[string]Distribution{}
	for _, each := range runs {
		report.Scorecards = append(report.Scorecards, each.scorecard)
		report.ConflictPhases = append(report.ConflictPhases, each.conflicts)
		for _, distribution := range each.distributions {
			summed := drawn[distribution.Name]
			summed.Name, summed.From = distribution.Name, distribution.From
			summed.Draws += distribution.Draws
			drawn[distribution.Name] = summed
		}
	}
	for _, name := range slices.Sorted(maps.Keys(drawn)) {
		report.Distributions = append(report.Distributions, drawn[name])
	}
	report.Measures = summarise(report.Scorecards)
	return report, nil
}

// seedRun is what a run of every seed keeps of the run of each seed: its scorecard, the
// conflicts it decided by the phase the issue stood in, and each distribution it drew a length
// from. The run of the first seed is kept whole beside them (Report.Result).
type seedRun struct {
	scorecard     Scorecard
	conflicts     ConflictCounts
	distributions []Distribution
}

// runEach is the whole run of the first seed, and what the output keeps of the run of each
// seed, in seed order. The runs are made side by side, as many at once as the machine runs
// threads: each holds its own state, and they share the window, the rules and the models,
// which no run writes to, so the results are those of the same runs made one after another.
// Each run is read down to what the output keeps of it as it ends, so the issues and the
// conflict decisions of no seed but the first outlive its run, however many seeds there are.
// It also answers whether the first seed's run took the simulator's recorded merge rule
// (recordedMergeRule), which every seed's run builds from the same name
// (AssumptionContext.RecordedMerge).
// The first error in seed order is the one answered, as a run of the seeds one after another
// would answer it.
func runEach(w window.Window, opts Options, seeds []uint64) (Result, []seedRun, bool, error) {
	var first Result
	recordedMerge := false
	runs := make([]seedRun, len(seeds))
	errs := make([]error, len(seeds))
	next := make(chan int)
	var running sync.WaitGroup
	for range min(runtime.GOMAXPROCS(0), len(seeds)) {
		running.Go(func() {
			for at := range next {
				each := opts
				each.Seed = seeds[at]
				r, err := prepare(w, each)
				if err != nil {
					errs[at] = err
					continue
				}
				if err := r.loop(); err != nil {
					errs[at] = err
					continue
				}
				if at > 0 {
					runs[at] = r.seedRun()
					continue
				}
				_, recordedMerge = r.merge.(recordedMergeRule)
				first = r.result(each)
				runs[at] = seedRun{
					scorecard: first.Scorecard, conflicts: first.Conflicts.ByPhase(), distributions: first.Distributions,
				}
			}
		})
	}
	for at := range seeds {
		next <- at
	}
	close(next)
	running.Wait()
	for at := range seeds {
		if errs[at] != nil {
			return Result{}, nil, false, errs[at]
		}
	}
	return first, runs, recordedMerge, nil
}

// seedRun is what a run of every seed keeps of this run, each part read as result reads it and
// in the same order: no list of its issues and no conflict decision outlives it.
func (r *run) seedRun() seedRun {
	return seedRun{
		conflicts:     ConflictReport{Decisions: r.conflicts.decisions}.ByPhase(),
		distributions: r.distributions(),
		scorecard:     Measure(r.timeline()),
	}
}

// ruleUsed is the rule of kind that name picks, with the parameters the name carried.
func ruleUsed(r *Registry, kind Kind, name string) (RuleUsed, error) {
	base, params, err := r.parse(kind, name)
	if err != nil {
		return RuleUsed{}, err
	}
	used := RuleUsed{Kind: kind, Rule: base}
	if len(params) > 0 {
		used.Params = params
	}
	return used, nil
}

// queueSettingsUsed is each stretch of the merge queue settings of each base branch of each
// repository the window holds, by repository and branch in order, with the source the window
// gives them and, beside settings that were taken rather than read from the ruleset's history,
// the largest number of that branch's queue's group runs in progress at once in the window.
func queueSettingsUsed(w window.Window) []QueueSettingsUsed {
	var used []QueueSettingsUsed
	for _, name := range slices.Sorted(maps.Keys(w.Repositories)) {
		repo := w.Repositories[name]
		for _, settings := range repo.QueueSettings {
			each := QueueSettingsUsed{Repo: name, Branch: settings.Branch, From: settings.From,
				Source: settings.Source, ReadAt: settings.ReadAt}
			if settings.Params != nil {
				each.Params = *settings.Params
			}
			at := slices.IndexFunc(repo.MostGroupsAtOnce, func(most window.GroupsAtOnce) bool {
				return most.Branch == settings.Branch
			})
			if at >= 0 {
				each.MostGroupsAtOnce = repo.MostGroupsAtOnce[at].Count
			}
			used = append(used, each)
		}
	}
	return used
}

// summarise is each measure of the scorecards over the seeds they were read from: its mean, its
// 95% interval and the standard error of its mean, in the order the scorecards name them. A
// measure one scorecard names and another does not stands at 0 in that other.
func summarise(cards []Scorecard) []Summary {
	if len(cards) == 0 {
		return nil
	}
	var names []string
	values := map[string][]float64{}
	for at, card := range cards {
		for _, measured := range MeasuresOf(card) {
			seen, held := values[measured.Name]
			if !held {
				names = append(names, measured.Name)
				seen = make([]float64, len(cards))
			}
			seen[at] = measured.Value
			values[measured.Name] = seen
		}
	}
	summaries := make([]Summary, 0, len(names))
	for _, name := range names {
		if slices.ContainsFunc(cards, func(card Scorecard) bool { return card.lacks(name) }) {
			continue
		}
		seeds := values[name]
		sorted := slices.Sorted(slices.Values(seeds))
		sum := 0.0
		for _, value := range seeds {
			sum += value
		}
		mean := sum / float64(len(seeds))
		summaries = append(summaries, Summary{
			Measure: name, Mean: mean,
			Low:           percentile(sorted, 0.025),
			High:          percentile(sorted, 0.975),
			StandardError: standardError(seeds, mean),
		})
	}
	return summaries
}

// standardError is the standard error of the mean of values: the sample standard deviation over
// the square root of how many there are, and 0 for fewer than two.
func standardError(values []float64, mean float64) float64 {
	if len(values) < 2 {
		return 0
	}
	squares := 0.0
	for _, value := range values {
		squares += (value - mean) * (value - mean)
	}
	return math.Sqrt(squares/float64(len(values)-1)) / math.Sqrt(float64(len(values)))
}
