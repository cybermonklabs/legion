package fit

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/signals"
	"github.com/sjawhar/legion/daemon/internal/sim"
	// The merge rules of the queue models register themselves in the simulator's registry,
	// and a forecast picks GitHub's own merge queue by name (forecastMerge).
	_ "github.com/sjawhar/legion/daemon/internal/sim/queue"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// This file is the forecast of the spec's R5: it runs a held-out window under the rule its
// parts name and the settings of its queues in force, taking from that window only its
// arrivals with their priorities and ranks, its dependencies, its queues' entries of other
// projects, the forward phases of each issue's work and the recorded openings and identities
// of asks. Every length and outcome, each send-back and its rework and each answer among them,
// comes from models fitted on other windows. Person pieces and approvals share one answer.
// The provider's tokens and the memory guard's kills come from the fitted load rates on the
// forecast's own work in flight. Of those two signals, the window gives only where it recorded
// each, the project's provider limits, and the state before its start: the tokens of each
// minute wholly before it and the kills before it.
// It runs the window once more with its recorded lengths and outcomes, so that a reader sees
// which part of an error comes from the models and which from the rule.

// forecastMerge is the merge rule a forecast runs under: GitHub's own merge queue, with the
// settings the held-out window holds in force and with each group's run, each removal's cause
// and each re-entry drawn from the models (R5).
const forecastMerge = "github-queue"

// forecastLine is the priority rule a forecast orders its line by where the admission rule it
// runs names none of its own (sim.LineOrder): the line the daemon runs today.
const forecastLine = "priority-first"

// smallError and largeError are the relative errors a cause is read by: a forecast misses a
// measure where its relative error passes largeError, the bound of 30% that R7 reads a
// signal's rate by, and a run keeps a measure where its relative error stands at or below
// smallError, a tenth.
const (
	smallError = 0.1
	largeError = 0.3
)

// Options is what a forecast takes: the held-out window with the name and the sha256 of its
// file, the models fitted on the other windows, the seeds to run, the commit of the simulator
// that runs it, and the registry the rules are picked from.
type Options struct {
	Window Window
	Models Models
	Seeds  []uint64
	Commit string
	Rules  *sim.Registry
}

// Row is one measure of R4 in the forecast: the record's own value, the forecast's mean over
// the seeds with its 95% interval and the standard error of that mean, the error and the
// relative error, and the value of the run with the window's recorded lengths and outcomes.
type Row struct {
	Measure       string  `json:"measure"`
	Recorded      float64 `json:"recorded"`
	Mean          float64 `json:"mean"`
	Low           float64 `json:"low"`
	High          float64 `json:"high"`
	StandardError float64 `json:"standardError"`
	Error         float64 `json:"error"`
	Relative      float64 `json:"relativeError"`
	// WithRecorded is the mean of the run with the window's recorded lengths and outcomes,
	// and RecordedRelative its own relative error.
	WithRecorded     float64 `json:"withRecordedLengths"`
	RecordedRelative float64 `json:"withRecordedLengthsRelativeError"`
}

// Miss is one of the five measures with the largest relative errors: the measure, its relative
// error, the cause the evidence holds or the words "no cause found", and the assumptions of R3
// that the miss puts in doubt.
type Miss struct {
	Measure     string  `json:"measure"`
	Relative    float64 `json:"relativeError"`
	Cause       string  `json:"cause"`
	Assumptions []int   `json:"assumptions"`
}

// SignalRate is one signal of R11 with its recorded and its forecast rate and the error
// between them, which R7 reads.
type SignalRate struct {
	Signal   string  `json:"signal"`
	Unit     string  `json:"unit"`
	Recorded float64 `json:"recorded"`
	Forecast float64 `json:"forecast"`
	Error    float64 `json:"error"`
}

// PhaseConflicts is the conflicts of one phase: how many the record holds, and how many the
// forecast decided, the mean over every seed it ran.
type PhaseConflicts struct {
	Phase    phase.Phase `json:"phase"`
	Recorded int         `json:"recorded"`
	Forecast float64     `json:"forecast"`
}

// Agreement is how far the reader's classifier agrees with GitHub's own removal reasons, with
// the count of removals whose cause came from the classifier.
type Agreement struct {
	Reasons  int `json:"reasons"`
	Agreed   int `json:"agreed"`
	Removals int `json:"removals"`
}

// Result is a forecast of one held-out window, and the document a person reads of it (Write).
type Result struct {
	Window   string    `json:"window"`
	SHA256   string    `json:"sha256"`
	Project  string    `json:"project"`
	From     time.Time `json:"from"`
	To       time.Time `json:"to"`
	Commit   string    `json:"commit"`
	Manifest Manifest  `json:"manifest"`
	Seeds    []uint64  `json:"seeds"`
	// Rules is the rule of each kind the forecast ran under, and Settings each stretch of
	// each queue's settings it ran under.
	Rules    []sim.RuleUsed          `json:"rules"`
	Settings []sim.QueueSettingsUsed `json:"queueSettings,omitempty"`
	// RecordedR3 is assumption-exposure metadata, not an extra row of R4.
	RecordedR3 sim.DemandDiagnostic `json:"recordedR3"`
	Incomplete []sim.ProjectionGap  `json:"incomplete,omitempty"`
	// Rows is every measure of R4 the window's record gives, and so none it cannot give
	// (sim.Scorecard.WaitingPodHours); Largest the five with the largest relative errors,
	// Signals each signal's rates, Conflicts the conflicts by phase and Agreement the
	// classifier's agreement with GitHub's reasons. ReadsLogged and ReadsBuilt are how many
	// conflict decisions of the forecast's first seed answered a read of a merge state the
	// daemon's log held and how many answered one the window's reader built (R2), and
	// Unanswered each read of one the window holds no verdict of git's for.
	Conflicts   []PhaseConflicts     `json:"conflicts"`
	ReadsLogged int                  `json:"readsLogged"`
	ReadsBuilt  int                  `json:"readsBuilt"`
	Unanswered  []sim.UnansweredRead `json:"unanswered,omitempty"`
	Rows        []Row                `json:"rows"`
	Largest     []Miss               `json:"largest"`
	Signals     []SignalRate         `json:"signals"`
	Agreement   Agreement            `json:"agreement"`
	// Distributions is each distribution the forecast drew a length or an outcome from.
	Distributions []sim.Distribution `json:"distributions,omitempty"`
}

// Forecast runs the held-out window under the rule its parts name, taking every length and
// outcome from the models, and answers the forecast of R5. It refuses models whose manifest
// names the held-out window, and a window whose parts name no one rule.
func Forecast(opts Options) (Result, error) {
	if read, holds := opts.Models.Manifest.Holds(opts.Window); holds {
		return Result{}, fmt.Errorf(
			"fit: these models were fitted on %s, which is the window this forecast is of: no fit of a held-out window's forecast reads that window (R5)",
			read.Name)
	}
	w := opts.Window.W
	rule, err := ruleOf(w)
	if err != nil {
		return Result{}, err
	}
	line, err := lineOf(opts.Rules, rule)
	if err != nil {
		return Result{}, err
	}
	seeds := opts.Seeds
	if len(seeds) == 0 {
		seeds = []uint64{1}
	}
	conflicts, loops, drawn, load := Drawn(opts.Models)
	forecast, err := sim.RunSeeds(w, sim.Options{
		Rules: opts.Rules, Admission: rule, Merge: forecastMerge, Priority: line,
		Seeds: seeds, Conflicts: &conflicts, Loops: loops, Lengths: drawn, Load: &load,
	})
	if err != nil {
		return Result{}, fmt.Errorf("fit: forecast %s: %w", opts.Window.Name, err)
	}
	recorded, err := sim.RunSeeds(w, sim.Options{
		Rules: opts.Rules, Admission: rule, Merge: forecastMerge, Priority: line, Seeds: seeds,
	})
	if err != nil {
		return Result{}, fmt.Errorf("fit: run %s with its recorded lengths: %w", opts.Window.Name, err)
	}

	card := sim.Score(w)
	out := Result{
		Window: opts.Window.Name, SHA256: opts.Window.SHA256, Project: w.Project,
		From: w.From, To: w.To, Commit: opts.Commit, Manifest: opts.Models.Manifest,
		Seeds: seeds, Rules: forecast.Picked, Settings: forecast.QueueSettings,
		Conflicts:     conflictsByPhase(w, forecast),
		ReadsLogged:   forecast.Conflicts.ReadsLogged,
		ReadsBuilt:    forecast.Conflicts.ReadsBuilt,
		Unanswered:    forecast.Conflicts.Unanswered,
		Distributions: forecast.Distributions,
	}
	out.RecordedR3 = card.DemandDiagnostics()
	out.Incomplete = append(out.Incomplete, card.Incomplete...)
	out.Incomplete = append(out.Incomplete, opts.Models.Load.Incomplete...)
	if len(opts.Models.Load.Incomplete) > 0 {
		var warning strings.Builder
		warning.WriteString(out.RecordedR3.Warning)
		for _, gap := range opts.Models.Load.Incomplete {
			if warning.Len() > 0 {
				warning.WriteString("; ")
			}
			warning.WriteString("incomplete fitted load: ")
			warning.WriteString(gap.Input.Subject)
			warning.WriteString(": ")
			warning.WriteString(gap.Input.Detail)
		}
		out.RecordedR3.Warning = warning.String()
	}
	for _, cards := range [][]sim.Scorecard{forecast.Scorecards, recorded.Scorecards} {
		for _, each := range cards {
			out.Incomplete = append(out.Incomplete, each.Incomplete...)
		}
	}
	out.Rows = rowsOf(card, forecast, recorded)
	out.Largest = largestOf(out.Rows, opts, forecast.Assumptions)
	out.Signals = signalRates(w, card, forecast, opts.Models.Load)
	out.Agreement = agreementOf(w)
	return out, nil
}

// ruleOf is the one rule the window's parts name, which a forecast runs the window under, and
// the refusal of a window whose parts name none or more than one.
func ruleOf(w window.Window) (string, error) {
	var names []string
	for _, part := range w.Parts {
		if part.Rule != "" && !slices.Contains(names, part.Rule) {
			names = append(names, part.Rule)
		}
	}
	switch len(names) {
	case 0:
		return "", fmt.Errorf("fit: the window's parts name no rule, and a forecast runs it under the rule its daemon ran (R5)")
	case 1:
		return names[0], nil
	}
	return "", fmt.Errorf("fit: the window's parts name more than one rule (%s), and a forecast runs one", strings.Join(names, ", "))
}

// lineOf is the priority rule a forecast orders its line by: the order the admission rule's
// own line ran in (sim.LineOrder), which for each recorded release is `rank`, since those
// releases banded no priority, and for the daemon's own rule is `priority-first`. A rule that
// names no order of its own leaves the line as the daemon runs it today.
func lineOf(registry *sim.Registry, rule string) (string, error) {
	if registry == nil {
		registry = sim.Rules
	}
	picked, err := sim.Pick[sim.AdmissionRule](registry, sim.Admission, rule)
	if err != nil {
		return "", fmt.Errorf("fit: the rule the window's parts name: %w", err)
	}
	if named, holds := picked.(sim.LineOrder); holds && named.LineOrder() != "" {
		return named.LineOrder(), nil
	}
	return forecastLine, nil
}

// rowsOf is one row for each measure of R4 the record gives (sim.MeasuresOf): the record's own
// value, the forecast's mean with its interval and its error, and the value of the run with the
// window's recorded lengths. A measure the record cannot give has no row, since it has no value
// to compare the forecast with.
func rowsOf(card sim.Scorecard, forecast, recorded sim.Report) []Row {
	means := summaries(forecast)
	keeping := summaries(recorded)
	rows := make([]Row, 0, len(means))
	for _, measured := range sim.MeasuresOf(card) {
		mean, available := means[measured.Name]
		kept, comparable := keeping[measured.Name]
		if !available || !comparable {
			continue
		}
		row := Row{
			Measure: measured.Name, Recorded: measured.Value,
			Mean: mean.Mean, Low: mean.Low, High: mean.High, StandardError: mean.StandardError,
			WithRecorded: kept.Mean,
		}
		row.Error = row.Mean - row.Recorded
		row.Relative = relative(row.Error, row.Recorded, measured.Name)
		row.RecordedRelative = relative(row.WithRecorded-row.Recorded, row.Recorded, measured.Name)
		rows = append(rows, row)
	}
	return rows
}

// summaries is each measure of a run over its seeds, by the measure's name.
func summaries(report sim.Report) map[string]sim.Summary {
	out := make(map[string]sim.Summary, len(report.Measures))
	for _, measure := range report.Measures {
		out[measure.Measure] = measure
	}
	return out
}

// relative is the error over the recorded value's magnitude, with a floor of one unit of the
// measure, so that measures in different units compare.
func relative(err, recorded float64, name string) float64 {
	return math.Abs(err) / max(math.Abs(recorded), unitOf(name))
}

// unitOf is one unit of the measure named: a hundredth of a share for the share of priority
// taken, and one issue, one hour, one minute or one round for every other measure, each of
// which the scorecard counts in whole units.
func unitOf(name string) float64 {
	if strings.Contains(name, "priorityTaken") {
		return 0.01
	}
	return 1
}

// largestOf is the five measures with the largest relative errors, each with the cause the
// evidence holds and the assumptions of R3 that the miss puts in doubt, of those the forecast's
// own run rests on (applicable, sim.Report.Assumptions).
func largestOf(rows []Row, opts Options, applicable []int) []Miss {
	ranked := slices.Clone(rows)
	slices.SortStableFunc(ranked, func(a, b Row) int {
		switch {
		case a.Relative > b.Relative:
			return -1
		case a.Relative < b.Relative:
			return 1
		}
		return strings.Compare(a.Measure, b.Measure)
	})
	// The held-out window's own models are fitted at the first miss whose cause asks for
	// them, since that fit runs the window's whole record through (Fit) and most forecasts
	// name no such miss.
	ownModels := sync.OnceValue(func() Models { return Fit([]Window{opts.Window}, opts.Commit) })
	out := make([]Miss, 0, 5)
	for _, row := range ranked[:min(5, len(ranked))] {
		out = append(out, Miss{
			Measure:     row.Measure,
			Relative:    row.Relative,
			Cause:       causeOf(row, opts.Models, ownModels),
			Assumptions: assumptionsOf(row.Measure, applicable),
		})
	}
	return out
}

// causeOf is the cause of one miss, named only where the evidence holds it: where the run with
// the window's recorded lengths gives a small error and the forecast a large one, the cause is
// the model whose fitted value differs most from the held-out window's own, named with both
// values; where both runs miss, the cause is the rule's model; otherwise no cause is found.
func causeOf(row Row, models Models, own func() Models) string {
	switch {
	case row.Relative > largeError && row.RecordedRelative <= smallError:
		if worst, held := furthest(models.Manifest.Parameters, own().Manifest.Parameters); held {
			return fmt.Sprintf("%s: its %s is %s on the windows the models were fitted on and %s on this window",
				worst.model, worst.name, sim.Number(worst.fitted), sim.Number(worst.held))
		}
		return "the models, which hold no parameter this window gives a value for"
	case row.Relative > largeError && row.RecordedRelative > largeError:
		return "the rule's model: the run with the window's recorded lengths and outcomes misses the measure as well"
	}
	return "no cause found"
}

// differing is one parameter whose fitted value differs from the held-out window's own.
type differing struct {
	model, name  string
	fitted, held float64
	apart        float64
}

// furthest is the parameter of the models whose fitted value differs most, in share of its own
// magnitude, from the same parameter fitted on the held-out window alone.
func furthest(fitted, held []Parameter) (differing, bool) {
	own := make(map[string]float64, len(held))
	for _, each := range held {
		own[each.Model+"/"+each.Name] = each.Value
	}
	var worst differing
	found := false
	for _, each := range fitted {
		value, holds := own[each.Model+"/"+each.Name]
		if !holds {
			continue
		}
		apart := math.Abs(each.Value-value) / max(math.Abs(each.Value), math.Abs(value), 1e-9)
		if !found || apart > worst.apart {
			worst, found = differing{model: each.Model, name: each.Name, fitted: each.Value, held: value, apart: apart}, true
		}
	}
	return worst, found
}

// assumptionsOf is the number of each assumption of R3 that the miss of the measure puts in
// doubt, of the applicable ones the forecast's run rests on: those that give a direction for the
// measure's own group, and, where no assumption does, those that move every measure alike, so
// that each miss names at least one.
func assumptionsOf(measure string, applicable []int) []int {
	group := sim.GroupOf(measure)
	var own, all []int
	for _, each := range sim.Assumptions {
		if !slices.Contains(applicable, each.Number) {
			continue
		}
		names, every := false, false
		for _, direction := range each.Directions {
			names = names || direction.Measure == group
			every = every || direction.Measure == sim.EveryMeasure
		}
		switch {
		case names:
			own = append(own, each.Number)
		case every:
			all = append(all, each.Number)
		}
	}
	if len(own) > 0 {
		return own
	}
	return all
}

// conflictsByPhase is the conflicts of each phase the record holds and the forecast decided,
// the forecast's the mean over every seed it ran, in the workflow's own order.
func conflictsByPhase(w window.Window, forecast sim.Report) []PhaseConflicts {
	recorded, drawn := map[phase.Phase]int{}, map[phase.Phase]int{}
	for _, stretch := range sim.WindowStretches(w) {
		if stretch.Conflict {
			recorded[stretch.Phase]++
		}
	}
	for _, counts := range forecast.ConflictPhases {
		for in, count := range counts {
			drawn[in] += count
		}
	}
	phases := slices.Collect(maps.Keys(recorded))
	for in := range drawn {
		if _, held := recorded[in]; !held {
			phases = append(phases, in)
		}
	}
	seeds := float64(len(forecast.ConflictPhases))
	out := make([]PhaseConflicts, 0, len(phases))
	for _, in := range orderedPhases(phases) {
		out = append(out, PhaseConflicts{
			Phase: in, Recorded: recorded[in], Forecast: share(float64(drawn[in]), seeds),
		})
	}
	return out
}

// signalRates is each signal of R11 with its recorded and its forecast rate: the uncached
// input tokens and the memory guard's kills by the load models at the work the forecast has
// in flight, the merge queues' wait and the share of slot-hours with no worker in a turn from
// the measures themselves, and the asks a person is waited on, which the held-out window
// gives and no model moves.
func signalRates(w window.Window, card sim.Scorecard, forecast sim.Report, load sim.LoadModel) []SignalRate {
	hours := w.To.Sub(w.From).Hours()
	means := summaries(forecast)
	mean := func(name string) float64 { return means[name].Mean }
	rates := make([]SignalRate, 0, len(signals.Names()))
	add := func(name, unit string, recorded, got float64) {
		rates = append(rates, SignalRate{Signal: name, Unit: unit, Recorded: recorded, Forecast: got, Error: got - recorded})
	}
	tokens, kills := recordedLoad(w)
	in := window.Span{From: w.From, To: w.To}
	asks := 0
	for _, key := range slices.Sorted(maps.Keys(w.Issues)) {
		for _, ask := range w.Issues[key].Asks {
			if in.Holds(ask.Opened) {
				asks++
			}
		}
	}
	flight := mean("inFlight.hours")
	add(signals.Idle, "the share of slot-hours with no worker in a turn",
		share(card.SlotHoursNoTurn, card.SlotHoursInTurn+card.SlotHoursNoTurn),
		share(mean("slotHours.noTurn"), mean("slotHours.inTurn")+mean("slotHours.noTurn")))
	add(signals.Queue, "the median minutes a pull request waits to merge",
		meanOverQueues(w, func(repo string) float64 { return card.Queues[repo].ToMerge.MedianMinutes }),
		meanOverQueues(w, func(repo string) float64 { return mean("queue[" + repo + "].toMerge.medianMinutes") }))
	if _, known := means["inFlight.hours"]; known && len(load.Incomplete) == 0 {
		add(signals.Provider, "uncached input tokens an hour",
			share(float64(tokens), hours), share(load.Tokens*flight*60, hours))
		add(signals.Kills, "kills an hour",
			share(float64(kills), hours), share(load.Kills*flight, hours))
	}
	add(signals.Approvals, "asks opened an hour",
		share(float64(asks), hours), share(float64(asks), hours))
	return rates
}

// meanOverQueues is the mean of a number read of each repository of the window that holds a
// merge queue — one whose settings the window holds — and 0 for a window with none.
func meanOverQueues(w window.Window, of func(repo string) float64) float64 {
	total, queues := 0.0, 0
	for _, name := range slices.Sorted(maps.Keys(w.Repositories)) {
		if len(w.Repositories[name].QueueSettings) == 0 {
			continue
		}
		total, queues = total+of(name), queues+1
	}
	return share(total, float64(queues))
}

// agreementOf is how far the reader's classifier agrees with GitHub's own removal reasons, and
// how many removals of the window took the cause the classifier gave.
func agreementOf(w window.Window) Agreement {
	out := Agreement{Removals: sim.ClassifiedRemovals(w)}
	if w.Validation == nil {
		return out
	}
	for _, reason := range w.Validation.RemovalReasons {
		out.Reasons++
		if reason.GitHubClass == reason.ClassifierClass {
			out.Agreed++
		}
	}
	return out
}
