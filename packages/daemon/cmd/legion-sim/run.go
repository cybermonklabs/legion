package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/fit"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// newRunCommand is `legion-sim run --window <file> --admission <rule> --merge <rule> --priority
// <rule> [--models <fit>] [--seed <n> | --seeds <from>-<to>] [--scenario <name>] [--slowdown
// <f>] [--json]`: it reads one window file, runs it under one rule of each kind picked by name,
// once for each seed, and prints what the run rested on, what became of each issue, and each
// measure of the spec's R4 with its mean, its 95% interval and its standard error over those
// seeds.
func newRunCommand(stdout io.Writer, rules *sim.Registry) *cobra.Command {
	var windowPath, sha256, admission, merge, priority, scenario, seeds, modelsPath string
	var gitDirs, answers, questionsOut []string
	var seed uint64
	var slowdown float64
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "run",
		Short: "run one recorded window under one admission, merge and priority rule",
		Long: "Run one recorded window file under one rule of each kind, picked by name\n" +
			"(`legion-sim rules` lists them), and print what became of each of its issues and\n" +
			"each measure of the window over the seeds it ran.\n" +
			"A rule's name may carry its parameters, as main+cap=150+p0bound=20.",
		Args: noArguments,
		RunE: func(*cobra.Command, []string) error {
			collectAtLimit()
			if windowPath == "" {
				return usageError{errors.New("--window is required")}
			}
			named, err := seedsNamed(seeds, seed)
			if err != nil {
				return usageError{err}
			}
			if !(slowdown > 0) || math.IsInf(slowdown, 1) {
				return usageError{fmt.Errorf("--slowdown %s is no factor: it is a finite number above 0, the slowdown for 42 more issues in flight",
					sim.Number(slowdown))}
			}
			scenario, err := sim.ScenarioNamed(scenario)
			if err != nil {
				return usageError{err}
			}
			clones, err := readRepoPaths("--git", "clones", gitDirs)
			if err != nil {
				return err
			}
			answerFiles, err := readRepoPaths("--answers", "answers files", answers)
			if err != nil {
				return err
			}
			questionFiles, err := readRepoPaths("--questions-out", "questions files", questionsOut)
			if err != nil {
				return err
			}
			if rule, _, _ := strings.Cut(merge, "+"); len(questionFiles) > 0 && rule != "recorded-window" {
				return usageError{fmt.Errorf("--questions-out writes the Git questions recorded-window plans, and --merge %s is no recorded-window rule", merge)}
			}
			w, _, err := window.Read(windowPath, sha256)
			if err != nil {
				return err
			}
			options := sim.Options{
				Rules: rules, Admission: admission, Merge: merge, Priority: priority,
				Seeds: named, Scenario: scenario, Slowdown: slowdown,
				GitDirs: clones, Answers: answerFiles, QuestionsOut: questionFiles,
			}
			if modelsPath != "" {
				models, err := fit.ReadModels(modelsPath)
				if err != nil {
					return err
				}
				conflicts, loops, lengths, load := fit.Drawn(models)
				options.Conflicts, options.Loops, options.Lengths, options.Load = &conflicts, loops, lengths, &load
			}
			report, err := sim.RunSeeds(w, options)
			if err != nil {
				return usageError{err}
			}
			output := struct {
				sim.Report
				RecordedR3 sim.DemandDiagnostic `json:"recordedR3"`
			}{Report: report, RecordedR3: sim.RecordedDemandDiagnostics(w)}
			if asJSON {
				encoder := json.NewEncoder(stdout)
				encoder.SetIndent("", "  ")
				return encoder.Encode(output)
			}
			printDemandDiagnostic(stdout, "record", output.RecordedR3)
			printRun(stdout, report)
			return nil
		},
	}
	cmd.Flags().StringVar(&windowPath, "window", "", "path to the window input file to run")
	cmd.Flags().StringVar(&sha256, "sha256", "", "the sha256 the window file must have, checked before it is read")
	cmd.Flags().StringVar(&admission, "admission", "main", "the admission rule to run under, with its parameters")
	cmd.Flags().StringVar(&merge, "merge", "recorded", "the merge rule to run under, with its parameters")
	cmd.Flags().StringVar(&priority, "priority", "priority-first", "the priority rule to run under, with its parameters")
	cmd.Flags().Uint64Var(&seed, "seed", 1, "the seed every draw of the run reads")
	cmd.Flags().StringVar(&seeds, "seeds", "", seedsHelp)
	cmd.Flags().StringVar(&modelsPath, "models", "",
		"a models file of `legion-sim fit`: lengths, outcomes, provider tokens and kills come from it")
	cmd.Flags().StringArrayVar(&gitDirs, "git", nil,
		"a captured local clone for recorded-window, as <owner>/<repo>=<path> (repeatable)")
	cmd.Flags().StringArrayVar(&answers, "answers", nil,
		"a Git answers file for recorded-window in place of a clone, as <owner>/<repo>=<path> (repeatable)")
	cmd.Flags().StringArrayVar(&questionsOut, "questions-out", nil,
		"a new file recorded-window writes a repository's distinct Git questions to after the first seed, as <owner>/<repo>=<path> (repeatable)")
	cmd.Flags().StringVar(&scenario, "scenario", string(sim.ScenarioNone),
		"the work of an issue the record never started: none, drawn or drawn-done")
	cmd.Flags().Float64Var(&slowdown, "slowdown", 1,
		"the slowdown factor f, a finite number above 0: a segment with 42 more issues in flight than the record takes f times its time")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the run's output as JSON")
	return cmd
}

// seedsBound is the most seeds one run makes: a run a seed, and a hundred is what the page's
// own example and the forecast run. A range or a list that names more is refused rather than
// run, and the bound is read before the seeds are held, so no text names a list too large for
// the memory of the machine.
const seedsBound = 10000

// seedsHelp is the help of the --seeds flag of `run` and of `forecast`, which both read it with
// seedsNamed.
const seedsHelp = "the seeds to run, as 1-100, 7 or 1,4,9; one run a seed, each seed once, 10000 seeds at most"

// seedsNamed is the seeds a run makes: those the text names, and the one seed otherwise. The
// text is a whole number, a range `<from>-<to>` or a list of either separated by commas. A
// range that ends at the largest whole number ends there, a text that names more than
// seedsBound seeds is refused, and so is a seed named twice, which every mean would weigh
// twice.
func seedsNamed(text string, seed uint64) ([]uint64, error) {
	if text == "" {
		return []uint64{seed}, nil
	}
	var seeds []uint64
	held := map[uint64]bool{}
	for part := range strings.SplitSeq(text, ",") {
		from, to, ranged := strings.Cut(part, "-")
		first, err := strconv.ParseUint(strings.TrimSpace(from), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("--seeds %q: %q is no whole number", text, from)
		}
		last := first
		if ranged {
			if last, err = strconv.ParseUint(strings.TrimSpace(to), 10, 64); err != nil {
				return nil, fmt.Errorf("--seeds %q: %q is no whole number", text, to)
			}
		}
		if last < first {
			return nil, fmt.Errorf("--seeds %q: the range %q ends before it begins", text, part)
		}
		for each := first; ; each++ {
			if held[each] {
				return nil, fmt.Errorf("--seeds %q: it names the seed %d twice, and a run made twice weighs twice in every mean",
					text, each)
			}
			if len(seeds) == seedsBound {
				return nil, fmt.Errorf("--seeds %q: it names more than %d seeds, the most one run makes", text, seedsBound)
			}
			held[each] = true
			seeds = append(seeds, each)
			if each == last {
				break
			}
		}
	}
	if len(seeds) == 0 {
		return nil, fmt.Errorf("--seeds %q names no seed", text)
	}
	return seeds, nil
}

// printRun writes a run's whole output as text: the rule of each kind with the parameters its
// name gave, the seeds, the scenario, the slowdown factor, the assumptions of R3 the measures
// rest on, each distribution a length was drawn from, each queue's settings with their source,
// the choices of the rule's own record the loop does not act on, the count of each kind of
// conflict decision with the model the questions git could not answer were drawn from and the
// reads the window's reader built, the removals the reader's classifier named, one line for
// each issue, the merge rule's own verdict of each entering pull request with the count of each
// kind of the verdicts it prints no row of and one line of each repository's Git questions
// (questionsLine), and each measure with its mean, its 95% interval and its standard error over
// the seeds.
func printRun(stdout io.Writer, report sim.Report) {
	picked := map[sim.Kind]sim.RuleUsed{}
	for _, rule := range report.Picked {
		picked[rule.Kind] = rule
	}
	for _, kind := range sim.Kinds {
		fmt.Fprintf(stdout, "%s: %s\n", kind, report.Rules[kind])
		for _, name := range slices.Sorted(maps.Keys(picked[kind].Params)) {
			fmt.Fprintf(stdout, "  %s=%s\n", name, picked[kind].Params[name])
		}
	}
	if len(report.Seeds) == 1 {
		fmt.Fprintf(stdout, "seed: %d\n", report.Seeds[0])
	} else {
		fmt.Fprintf(stdout, "seeds: %s\n", seedsText(report.Seeds))
	}
	fmt.Fprintf(stdout, "scenario: %s\n", report.Scenario)
	fmt.Fprintf(stdout, "slowdown: %s\n", sim.Number(report.Slowdown))
	fmt.Fprintf(stdout, "assumptions: %s\n", numbersText(report.Assumptions))
	for _, drawn := range report.Distributions {
		fmt.Fprintf(stdout, "drawn from: %s, %d draws of %s\n", drawn.From, drawn.Draws, drawn.Name)
	}
	for _, settings := range report.QueueSettings {
		queue := settings.Repo
		if settings.Branch != "" {
			queue += " " + settings.Branch
		}
		fmt.Fprintf(stdout, "queue settings %s: %s from %s, group size %d, build limit %d\n",
			queue, settings.Source, sim.Moment(settings.From),
			settings.Params.MaxEntriesToMerge, settings.Params.MaxEntriesToBuild)
	}
	for _, choice := range report.RecordedChoices {
		fmt.Fprintf(stdout, "recorded choice %s: %s\n", choice.Choice, choice.Value)
	}
	for _, source := range sim.ConflictSources {
		fmt.Fprintf(stdout, "conflicts %s: %d\n", source, report.Conflicts.Counts[source])
	}
	fmt.Fprintf(stdout, "conflict model: %s\n", report.Conflicts.Model)
	fmt.Fprintf(stdout, "reads of a merge state: %d logged, %d built\n",
		report.Conflicts.ReadsLogged, report.Conflicts.ReadsBuilt)
	fmt.Fprintf(stdout, "removals the classifier named: %d\n", report.ClassifiedRemovals)
	if len(report.UnrecordedSignals) > 0 {
		fmt.Fprintf(stdout, "signals with no reading: %s\n", strings.Join(report.UnrecordedSignals, ", "))
	}
	fmt.Fprintf(stdout, "issues: %d\n", len(report.Issues))
	for _, key := range slices.Sorted(maps.Keys(report.Issues)) {
		issue := report.Issues[key]
		slots := make([]string, len(issue.Slots))
		for i, slot := range issue.Slots {
			slots[i] = sim.Moment(slot.Taken) + "-" + sim.Moment(slot.Given)
		}
		fmt.Fprintf(stdout, "  %s: started %s, slots [%s], done %s\n",
			key, sim.Moment(issue.FirstStart), strings.Join(slots, " "), sim.Moment(issue.Done))
	}
	if len(report.EntryVerdicts) > 0 {
		fmt.Fprintf(stdout, "merge window verdicts (first seed): retained row bound %d\n", report.EntryVerdictBound)
		for _, kind := range slices.Sorted(maps.Keys(report.EntryVerdictCounts)) {
			fmt.Fprintf(stdout, "  %s: %d\n", kind, report.EntryVerdictCounts[kind])
		}
		fmt.Fprintln(stdout, "  other rows (not printed):")
		for _, kind := range slices.Sorted(maps.Keys(report.OtherVerdictCounts)) {
			fmt.Fprintf(stdout, "    %s: %d\n", kind, report.OtherVerdictCounts[kind])
		}
		for _, questions := range report.Questions {
			fmt.Fprintf(stdout, "  %s\n", questionsLine(questions))
		}
		for _, v := range report.EntryVerdicts {
			fmt.Fprintf(stdout, "  %s at %s entry #%d: #%d %s %s (queue cap %d, %s mode)\n",
				v.Repo, v.At, v.Entry, v.PullRequest, v.Head, v.Kind, v.QueueCap, v.ApprovalMode)
			fmt.Fprintf(stdout, "    %s\n", v.Line)
			if len(v.Unread) > 0 {
				fmt.Fprintf(stdout, "    unread: %s\n", strings.Join(v.Unread, "; "))
			}
			if len(v.Missing) > 0 {
				fmt.Fprintf(stdout, "    missing: %s\n", strings.Join(v.Missing, ", "))
			}
		}
	}
	if len(report.EntryVerdicts) == 0 {
		for _, questions := range report.Questions {
			fmt.Fprintln(stdout, questionsLine(questions))
		}
	}
	fmt.Fprintln(stdout, "measures:")
	for _, measure := range report.Measures {
		fmt.Fprintf(stdout, "  %s: mean %s, 95%% interval %s to %s, standard error %s\n",
			measure.Measure, sim.Number(measure.Mean), sim.Number(measure.Low), sim.Number(measure.High),
			sim.Number(measure.StandardError))
	}
}

// questionsLine is one repository's account of the Git questions a run planned at its entry
// steps, as the text output prints it. A distinct count that reached its bound says it is a
// lower bound.
func questionsLine(q sim.QuestionReport) string {
	return fmt.Sprintf("questions %s: %d entry steps, %d with no read moment or base, %d listed (%s), "+
		"%d covered by a recorded Git gap, %d unanswered, carry %d listed (%s), most in one step %d",
		q.Repo, q.Steps, q.Unplanned, q.Asked, distinctText(q.Distinct, q.DistinctCapped),
		q.Covered, q.Unanswered, q.CarryAsked, distinctText(q.CarryDistinct, q.CarryDistinctCapped), q.MaxPerStep)
}

// distinctText is a distinct count as questionsLine writes it.
func distinctText(distinct int, capped bool) string {
	if capped {
		return fmt.Sprintf("%d distinct, at least: counting stopped at the bound", distinct)
	}
	return fmt.Sprintf("%d distinct", distinct)
}

// seedsText is the seeds as the text output names them: `<first>-<last>` for a run of every
// seed from one to another, and the seeds themselves otherwise.
func seedsText(seeds []uint64) string {
	run := true
	for at := 1; at < len(seeds); at++ {
		run = run && seeds[at] == seeds[at-1]+1
	}
	if run && len(seeds) > 1 {
		return fmt.Sprintf("%d-%d", seeds[0], seeds[len(seeds)-1])
	}
	words := make([]string, len(seeds))
	for at, seed := range seeds {
		words[at] = strconv.FormatUint(seed, 10)
	}
	return strings.Join(words, ",")
}

// numbersText is a list of numbers separated by commas, as the text output names the
// assumptions a run rests on.
func numbersText(numbers []int) string {
	words := make([]string, len(numbers))
	for at, number := range numbers {
		words[at] = strconv.Itoa(number)
	}
	return strings.Join(words, ", ")
}
