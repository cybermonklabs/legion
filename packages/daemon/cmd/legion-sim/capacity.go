package main

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity/compare"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity/events"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity/jobs"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity/selection"
	"github.com/sjawhar/legion/daemon/internal/sim/collect"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

func newCapacityCommand(stdout io.Writer) *cobra.Command {
	var rawDir, windowPath, out, selectionInput string
	var clones []string
	inputs := &cobra.Command{
		Use:   "inputs",
		Short: "write strict, versioned capacity facts from a raw directory and its window, without network reads",
		Args:  noArguments,
		RunE: func(cmd *cobra.Command, _ []string) error {
			for _, field := range []struct{ flag, value string }{{"--raw", rawDir}, {"--window", windowPath}, {"--out", out}} {
				if field.value == "" {
					return usageError{fmt.Errorf("%s is required", field.flag)}
				}
			}
			if len(clones) == 0 {
				return usageError{errors.New("--git-dir is required: a local clone, or <owner>/<repo>=<clone> (repeatable)")}
			}
			facts, err := raw.ReadCapacity(rawDir)
			if err != nil {
				return err
			}
			qualified := clones
			if len(clones) == 1 && !strings.Contains(clones[0], "=") {
				repository := ""
				for repo, r := range facts.Repositories {
					if r.Coverage != nil && !r.Coverage.OccupancyOnly {
						if repository != "" {
							return usageError{errors.New("--git-dir needs <owner>/<repo>=<clone> for multiple project repositories")}
						}
						repository = repo
					}
				}
				if repository == "" {
					return usageError{errors.New("--git-dir has no collected project repository to name")}
				}
				qualified = []string{repository + "=" + clones[0]}
			}
			gitDirs, err := readGitDirs(qualified)
			if err != nil {
				return err
			}
			w, windowDigest, err := window.Read(windowPath, "")
			if err != nil {
				return err
			}
			if err := collect.LocalCapacitySources(cmd.Context(), &facts, gitDirs); err != nil {
				return err
			}
			var input *selection.SelectionInput
			if selectionInput != "" {
				read, _, err := selection.ReadSelectionInput(selectionInput)
				if err != nil {
					return err
				}
				input = &read
			}
			// Each project repository's runs are proven, their changed paths read and the simulated
			// workloads prepared in its clone, before the input is bound, so the workflow files a
			// proof reads are among the input's sources; each run a trace manifest named is proven
			// too, in a repository read for traces alone as much as in a project repository, and the
			// files each job of a traced run reads are read at the run's execution revision, its
			// proven workflow revision and the final head, which a trace's step keys and a candidate
			// trace's content proof read.
			prepared := map[string]*selection.Facts{}
			readAt := time.Now().UTC().Truncate(time.Second)
			for repo, dir := range gitDirs {
				r := facts.Repositories[repo]
				if r == nil {
					continue
				}
				git, final := collect.NewSelectionGit(cmd.Context(), dir), ""
				if r.Coverage != nil {
					final = r.Coverage.CandidateRevision
				}
				var f selection.Facts
				switch {
				case r.Coverage != nil && !r.Coverage.OccupancyOnly:
					f = selection.PrepareFacts(repo, r, git, input, final, readAt)
				case len(r.TracedRuns) > 0:
					f = selection.TracedFacts(repo, r, git, readAt)
				default:
					continue
				}
				prepared[repo] = &f
				capacity.PrepareTraceContent(repo, r, git, &f, final, readAt)
			}
			in, err := capacity.BuildInputs(facts, w, windowDigest)
			if err != nil {
				return err
			}
			if len(prepared) > 0 {
				in.Selection = prepared
			}
			digest, size, err := capacity.WriteInputs(out, in)
			if err != nil {
				return err
			}
			fmt.Fprintf(stdout, "sha256: %s\nsize: %d\nmissing: %d\n", digest, size, len(in.Missing))
			return nil
		},
	}
	inputs.Flags().StringVar(&rawDir, "raw", "", "the collected raw directory, verified against raw.json")
	inputs.Flags().StringVar(&windowPath, "window", "", "the format-3 window built from this raw directory")
	inputs.Flags().StringArrayVar(&clones, "git-dir", nil, "a local clone, or <owner>/<repo>=<clone> (repeatable); no fetching is allowed")
	inputs.Flags().StringVar(&out, "out", "", "the gzip JSON capacity input file to write atomically")
	inputs.Flags().StringVar(&selectionInput, "selection-input", "", "the selection input a source-(4) candidate's generator capture is read from (optional)")
	return group(&cobra.Command{Use: "capacity", Short: "prepare recorded capacity replay inputs"}, inputs, newManifestCommand(stdout),
		newSelectionInputCommand(stdout), newSelectCommand(stdout), newPoliciesCommand(stdout), newSourcesCommand(stdout),
		newCapacityRunCommand(stdout))
}

// newPoliciesCommand is `legion-sim capacity policies --capacity-input <file> --workload
// <historical|sha> [--background <file> [--canceller-caller <caller_id>]] [--traces <file>
// --trace-bindings <file>] [--commit <sha>] --runner-out <file> --cancellation-out <file>`: it
// writes the runner policy and the cancellation policy of the workload from a capacity input
// (capacity.BuildRunnerPolicy, capacity.BuildCancellationPolicy), each in canonical JSON, and prints
// each file's SHA-256, the run header's runner_policy_digest and cancellation_policy_digest. The
// background manifest, the trace manifest and its bindings file are each read strictly; the
// canceller caller is the background manifest's caller whose per-call records are the webhook
// canceller's calls, and the started act's call times come from the traces. It reads no network,
// and writes neither file where either policy cannot be written.
func newPoliciesCommand(stdout io.Writer) *cobra.Command {
	var capacityInput, workload, background, canceller, traces, bindings, commit, runnerOut, cancellationOut string
	cmd := &cobra.Command{
		Use:   "policies",
		Short: "write the runner policy and the cancellation policy of a workload from a capacity input, without network reads",
		Long: "Write the runner policy of a workload (each pool with its capacity, its repositories, the runner labels of\n" +
			"the recorded jobs it takes and the competing occupancy it includes) and its cancellation policy (each\n" +
			"cancelling act at each workload revision, with its trigger, actor, request time, the request-to-stop\n" +
			"delays the record's direct evidence gives, and its calls). A fact the capacity input lacks is named,\n" +
			"and the policy is then incomplete: never a pool with no limit, and never a delay the record does not join.\n" +
			"--traces and --trace-bindings give the started act's request the force-cancel call's own time from the\n" +
			"cancel-started job's trace; --canceller-caller names the --background caller whose per-call records are\n" +
			"Dispatch's webhook canceller's calls, and an id the manifest does not hold is refused.",
		Args: noArguments,
		RunE: func(*cobra.Command, []string) error {
			for _, field := range []struct{ flag, value string }{{"--capacity-input", capacityInput}, {"--workload", workload},
				{"--runner-out", runnerOut}, {"--cancellation-out", cancellationOut}} {
				if field.value == "" {
					return usageError{fmt.Errorf("%s is required", field.flag)}
				}
			}
			switch {
			case (traces == "") != (bindings == ""):
				return usageError{errors.New("--traces and --trace-bindings are given together: a trace manifest is read with its bindings file")}
			case canceller != "" && background == "":
				return usageError{errors.New("--canceller-caller names a caller of the --background manifest, which is not given")}
			}
			in, inputDigest, err := capacity.ReadInputs(capacityInput, "")
			if err != nil {
				return err
			}
			extra := capacity.PolicyInputs{CancellerCaller: canceller}
			if background != "" {
				m, digest, err := capacity.ReadBackgroundManifest(background)
				if err != nil {
					return err
				}
				extra.Background, extra.BackgroundDigest = &m, &digest
			}
			if traces != "" {
				set, err := readTraceSet(in, traces, bindings, workload)
				if err != nil {
					return err
				}
				extra.Traces = &set
			}
			producer := commitOf(commit)
			runner, err := capacity.BuildRunnerPolicy(in, inputDigest, extra.BackgroundDigest, workload, producer)
			if err != nil {
				return err
			}
			cancellation, err := capacity.BuildCancellationPolicy(in, inputDigest, extra, workload, producer)
			if err != nil {
				return err
			}
			runnerDigest, _, err := capacity.WriteRunnerPolicy(runnerOut, runner)
			if err != nil {
				return err
			}
			cancellationDigest, _, err := capacity.WriteCancellationPolicy(cancellationOut, cancellation)
			if err != nil {
				return err
			}
			observations := 0
			for _, act := range cancellation.Acts {
				observations += len(act.Observations)
			}
			fmt.Fprintf(stdout, "runner_policy_digest: %s\ncancellation_policy_digest: %s\n", runnerDigest, cancellationDigest)
			fmt.Fprintf(stdout, "runner policy: %s, %d pools, %d gaps\n", runner.Status, len(runner.Pools), len(runner.Incomplete))
			fmt.Fprintf(stdout, "cancellation policy: %s, %d acts, %d observations, %d gaps\n", cancellation.Status, len(cancellation.Acts), observations,
				len(cancellation.Incomplete))
			fmt.Fprintf(stdout, "record: %s to %s\n", in.From.UTC().Format(time.RFC3339), in.End.UTC().Format(time.RFC3339))
			return nil
		},
	}
	cmd.Flags().StringVar(&capacityInput, "capacity-input", "", "the capacity input that capacity inputs wrote")
	cmd.Flags().StringVar(&workload, "workload", "", "historical, or the candidate's final head commit")
	cmd.Flags().StringVar(&background, "background", "", "API-contract v18's background manifest, read strictly, whose digest each policy names (optional)")
	cmd.Flags().StringVar(&canceller, "canceller-caller", "", "the caller id of the background manifest whose per-call records give the webhook canceller's request times (optional)")
	cmd.Flags().StringVar(&traces, "traces", "", "a trace manifest whose cancel-started job's trace gives the started act's call times (optional)")
	cmd.Flags().StringVar(&bindings, "trace-bindings", "", "the trace bindings file written beside --traces")
	cmd.Flags().StringVar(&commit, "commit", "", "the commit of the simulator, read from the build where it is not given")
	cmd.Flags().StringVar(&runnerOut, "runner-out", "", "the runner policy to write atomically")
	cmd.Flags().StringVar(&cancellationOut, "cancellation-out", "", "the cancellation policy to write atomically")
	return cmd
}

// readTraceSet reads a trace manifest and its bindings file strictly and binds each trace to the
// collected job its binding names in the capacity input, under workload (capacity.BindTraces).
func readTraceSet(in capacity.Inputs, traces, bindings, workload string) (capacity.TraceSet, error) {
	m, manifestDigest, err := capacity.ReadTraceManifest(traces)
	if err != nil {
		return capacity.TraceSet{}, err
	}
	b, bindingsDigest, err := capacity.ReadTraceBindings(bindings, m, manifestDigest)
	if err != nil {
		return capacity.TraceSet{}, err
	}
	return capacity.BindTraces(in, m, manifestDigest, b, bindingsDigest, workload)
}

// newSourcesCommand is `legion-sim capacity sources --window <file> --capacity-input <file> --manifest
// <file> [--commit <sha>] --out <file>`: it writes API-contract v18's event-source manifest of a
// replay span (capacity.BuildEventSources) from the window, the capacity input built from it and the
// arrival manifest drawn over it, each read strictly, in canonical JSON, and prints the file's
// SHA-256, the run header's event_source_manifest_digest, its status and each fact it lacks. It
// reads no network.
func newSourcesCommand(stdout io.Writer) *cobra.Command {
	var windowPath, capacityInput, manifest, commit, out string
	cmd := &cobra.Command{
		Use:   "sources",
		Short: "write the event-source manifest of a window's recorded events under an arrival manifest, without network reads",
		Long: "Write API-contract v18's event-source manifest of a window: each recorded (workflow, event) class of the\n" +
			"capacity input's runs in the window's reach, as one source for each way its runs are played, with its source\n" +
			"kind, scaling rule, recorded count and run ids, and each queue settings change and jump of the window's record\n" +
			"as a queue source. A selected pull request's events follow its copies at their offsets from its ready second;\n" +
			"a schedule keeps its cron strings at each workload revision; a class whose dependence on the arrivals is not\n" +
			"known takes an explicit bound, never zero; a class no rule knows, and a class the candidate adds or removes,\n" +
			"stays a source; each fact the inputs lack is named, and the manifest is then incomplete.",
		Args: noArguments,
		RunE: func(*cobra.Command, []string) error {
			for _, field := range []struct{ flag, value string }{{"--window", windowPath}, {"--capacity-input", capacityInput},
				{"--manifest", manifest}, {"--out", out}} {
				if field.value == "" {
					return usageError{fmt.Errorf("%s is required", field.flag)}
				}
			}
			w, windowDigest, err := window.Read(windowPath, "")
			if err != nil {
				return err
			}
			in, inputDigest, err := capacity.ReadInputs(capacityInput, "")
			if err != nil {
				return err
			}
			m, manifestDigest, err := capacity.ReadManifest(manifest)
			if err != nil {
				return err
			}
			sources, err := capacity.BuildEventSources(w, windowDigest, in, inputDigest, m, manifestDigest, commitOf(commit))
			if err != nil {
				return err
			}
			digest, _, err := capacity.WriteEventSources(out, sources)
			if err != nil {
				return err
			}
			runs, bounded := 0, 0
			for _, source := range sources.Sources {
				runs += source.RecordedCount
				if source.ScalingRule == capacity.ScaleExplicitBound {
					bounded++
				}
			}
			gaps := sources.Gaps()
			fmt.Fprintf(stdout, "event_source_manifest_digest: %s\n", digest)
			fmt.Fprintf(stdout, "sources: %d, of %d recorded events, %d bounded\n", len(sources.Sources), runs, bounded)
			fmt.Fprintf(stdout, "span: %s to %s\n", w.From.UTC().Format(time.RFC3339), w.End().UTC().Format(time.RFC3339))
			fmt.Fprintf(stdout, "status: %s, %d gaps\n", sources.Status(), len(gaps))
			for _, gap := range gaps {
				fmt.Fprintf(stdout, "gap: %s %s: %s\n", gap.Repository, gap.Subject, gap.Reason)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&windowPath, "window", "", "the window the capacity input and the arrival manifest were built from")
	cmd.Flags().StringVar(&capacityInput, "capacity-input", "", "the capacity input that capacity inputs wrote")
	cmd.Flags().StringVar(&manifest, "manifest", "", "the arrival manifest that capacity manifest wrote, read strictly")
	cmd.Flags().StringVar(&commit, "commit", "", "the commit of the simulator, read from the build where it is not given")
	cmd.Flags().StringVar(&out, "out", "", "the event-source manifest to write atomically")
	return cmd
}

// newManifestCommand is `legion-sim capacity manifest [--purpose <capacity|heldout_validation|
// settings_reading>] --census <file> --seed <n> [--target 9440] --out <file>`: it reads a census
// reading strictly (capacity.ReadCensus), draws the arrival manifest its run purpose expects
// (capacity.BuildPurposeManifest), records the build's commit as the manifest's producer, and
// writes the manifest atomically. It reads no network: a person or role uploads the file, a
// performance purpose's as a document of its own, never as a version of the capacity manifest.
func newManifestCommand(stdout io.Writer) *cobra.Command {
	var purposeWord, censusPath, seed, target, out string
	cmd := &cobra.Command{
		Use:   "manifest",
		Short: "draw the arrival manifest a run purpose expects of a census reading, without network reads",
		Long: "Draw the arrival manifest a run purpose expects of a census reading. For capacity, the\n" +
			"default, each ready row's head arrives at its ready second as ⌊9440/N⌋ copies, and the\n" +
			"9440 − N·⌊9440/N⌋ sources a seeded draw takes arrive once more: --target is required and\n" +
			"must be 9440. For heldout_validation and settings_reading, each ready row of the census's\n" +
			"own repository and cohort arrives once at its ready second, N copies in all, and nothing is\n" +
			"drawn: --target is refused. For every purpose it refuses a census whose discovery is not\n" +
			"complete or that holds an incomplete row, naming them, a census with no ready row, and an\n" +
			"N above the target.",
		Args: noArguments,
		RunE: func(c *cobra.Command, _ []string) error {
			for _, field := range []struct{ flag, value string }{{"--census", censusPath}, {"--seed", seed}, {"--out", out}} {
				if field.value == "" {
					return usageError{fmt.Errorf("%s is required", field.flag)}
				}
			}
			purpose, err := capacity.ParseRunPurpose(purposeWord)
			if err != nil {
				return usageError{fmt.Errorf("--purpose: %w", err)}
			}
			drawSeed, err := strconv.ParseUint(seed, 10, 64)
			if err != nil {
				return usageError{fmt.Errorf("--seed %q is no decimal from 0 to 18446744073709551615", seed)}
			}
			switch {
			case purpose.Performance() && c.Flags().Changed("target"):
				return usageError{fmt.Errorf("--target is refused for %s: each of the census's N ready rows arrives once, N copies in all", purpose)}
			case !purpose.Performance() && target == "":
				return usageError{fmt.Errorf("--target is required for %s", purpose)}
			case !purpose.Performance() && target != strconv.Itoa(capacity.CapacityTarget):
				return usageError{fmt.Errorf("--target %q: a %s manifest holds %d copies", target, purpose, capacity.CapacityTarget)}
			}
			census, censusDigest, err := capacity.ReadCensus(censusPath)
			if err != nil {
				return err
			}
			m, err := capacity.BuildPurposeManifest(purpose, census, censusDigest, drawSeed, commitOf(""))
			if err != nil {
				return err
			}
			digest, size, err := capacity.WriteManifest(out, m)
			if err != nil {
				return err
			}
			fmt.Fprintf(stdout, "purpose: %s\ncensus: %s\nn: %d\ncopies: %d each, %d drawn with one more, %d in all\nsha256: %s\nsize: %d\n",
				purpose, censusDigest, m.N, m.Target/m.N, len(m.Remainder), m.Target, digest, size)
			return nil
		},
	}
	cmd.Flags().StringVar(&purposeWord, "purpose", string(capacity.PurposeCapacity),
		"the run purpose whose arrivals the manifest holds: capacity, heldout_validation or settings_reading")
	cmd.Flags().StringVar(&censusPath, "census", "", "the census reading to draw from, read strictly")
	cmd.Flags().StringVar(&seed, "seed", "", "the remainder draw's seed, a decimal from 0 to 18446744073709551615; required, 0 included, "+
		"and named by a performance manifest, which draws nothing")
	cmd.Flags().StringVar(&target, "target", "", "the copies a capacity manifest makes in all: required for capacity, and 9440, "+
		"a recorded week's; refused for a performance purpose, whose N ready rows each arrive once")
	cmd.Flags().StringVar(&out, "out", "", "the JSON arrival manifest to write atomically")
	return cmd
}

// newSelectionInputCommand is `legion-sim capacity selection-input --filters-dir <dir> --out
// <file>`: one strict JSON file holding each generator run under <dir> whole, keyed by the need
// it answers (selection.BuildSelectionInput), whose SHA-256 is the run's selection_input_digest.
// It runs no generator and reads no network.
func newSelectionInputCommand(stdout io.Writer) *cobra.Command {
	var filtersDir, out string
	cmd := &cobra.Command{
		Use:   "selection-input",
		Short: "write the generator runs under a directory as one strict selection input, without network reads",
		Args:  noArguments,
		RunE: func(*cobra.Command, []string) error {
			for _, field := range []struct{ flag, value string }{{"--filters-dir", filtersDir}, {"--out", out}} {
				if field.value == "" {
					return usageError{fmt.Errorf("%s is required", field.flag)}
				}
			}
			in, err := selection.BuildSelectionInput(filtersDir)
			if err != nil {
				return err
			}
			digest, err := selection.WriteSelectionInput(out, in)
			if err != nil {
				return err
			}
			fmt.Fprintf(stdout, "selection_input_digest: %s\nentries: %d\n", digest, len(in.Entries))
			return nil
		},
	}
	cmd.Flags().StringVar(&filtersDir, "filters-dir", "", "the directory of generator runs, one directory with a run.json each")
	cmd.Flags().StringVar(&out, "out", "", "the selection input to write atomically")
	return cmd
}

// newSelectCommand is `legion-sim capacity select --capacity-input <file> --selection-input <file>
// --workload <historical|sha> --out <file>`: each recorded event's runs, jobs, concurrency groups,
// the provenance each used and each incomplete selection with its reason (selection.SelectRecorded).
// It reads workflows as data and runs none of them, nor any generator, and reads no network.
func newSelectCommand(stdout io.Writer) *cobra.Command {
	var capacityInput, selectionInput, workload, out string
	cmd := &cobra.Command{
		Use:   "select",
		Short: "write which runs, jobs and concurrency groups each recorded event starts, without network reads",
		Args:  noArguments,
		RunE: func(*cobra.Command, []string) error {
			for _, field := range []struct{ flag, value string }{{"--capacity-input", capacityInput},
				{"--selection-input", selectionInput}, {"--workload", workload}, {"--out", out}} {
				if field.value == "" {
					return usageError{fmt.Errorf("%s is required", field.flag)}
				}
			}
			in, inputDigest, err := capacity.ReadInputs(capacityInput, "")
			if err != nil {
				return err
			}
			filters, filtersDigest, err := selection.ReadSelectionInput(selectionInput)
			if err != nil {
				return err
			}
			doc, err := selection.SelectRecorded(in.Repositories, in.Selection, filters, workload)
			if err != nil {
				return err
			}
			doc.CapacityInputDigest, doc.SelectionInputDigest = inputDigest, filtersDigest
			digest, err := selection.WriteDocument(out, doc)
			if err != nil {
				return err
			}
			counts := map[string]int{}
			for _, event := range doc.Events {
				counts[event.Status]++
			}
			fmt.Fprintf(stdout, "sha256: %s\nevents: %d\nrun: %d\nincomplete: %d\nfault: %d\n", digest, len(doc.Events),
				counts[selection.StatusRun], counts[selection.StatusIncomplete], counts[selection.StatusFault])
			return nil
		},
	}
	cmd.Flags().StringVar(&capacityInput, "capacity-input", "", "the capacity input that capacity inputs wrote, with its prepared selection facts")
	cmd.Flags().StringVar(&selectionInput, "selection-input", "", "the selection input that capacity selection-input wrote")
	cmd.Flags().StringVar(&workload, "workload", "", "historical, or the candidate's final head commit")
	cmd.Flags().StringVar(&out, "out", "", "the selection document to write atomically")
	return cmd
}

// The rules a capacity run runs under: the simulator's own defaults for a window whose issues the
// run does not touch. A copy is no issue of the window, so the admission rule (the daemon's own,
// record.MainRule) and the priority rule (the line by rank) read only the window's own issues,
// and the merge rule is GitHub's merge queue, the one rule a capacity run plays.
const (
	capacityAdmission = "main"
	capacityMerge     = "github-queue"
	capacityPriority  = "rank"
)

// The values of `capacity run --multiplicity`: each source's first copy alone, the recorded load,
// or every copy the arrival manifest holds.
const (
	multiplicityOne      = "one"
	multiplicityManifest = "manifest"
)

// shownReasons is how many of a run's reasons for an incomplete result the summary prints, after
// their count; the rest are counted on the line that follows.
const shownReasons = 20

// newCapacityRunCommand is `legion-sim capacity run --window <file> --capacity-input <file>
// --manifest <file> --sources <file> --selection-input <file> --runner-policy <file>
// --cancellation-policy <file> --mode <recorded_schedule|simulated_historical|candidate>
// --multiplicity <one|manifest> --workload <historical|sha> --seeds <list> --scenarios <list>
// --traces <file> --trace-bindings <file> --trace-reference <file> --background <file> --limits
// <file> --request-input-out <file> [--recorded-observations <file> --recorded-observation-bindings
// <file> --recorded-reference <file>] [--reader-report <file>] [--events-dir <dir>
// --manifest-ref <ref> --contract-ref <ref> [--report <file>]]`: it reads each input strictly and
// holds them to one another (they name one window, one
// capacity input and one workload), selects each recorded event's runs (selection.SelectRecorded; a
// repository whose prepared selection facts the input lacks has its runs incomplete, named), runs
// the capacity run in memory once for each seed and scenario, each with a job model of its own, and
// prints a short summary of each: its runs, its jobs, the peak occupancy of each pool, and its
// verdict, incomplete with each reason where it is. With the request inputs it binds each trace to
// its collected job, writes the request-input sidecar before the runs, at target load checks the
// reader App's windows and writes the reader report where one is asked for, places each project
// job instance's traced requests on the run's clock, and prints each budget's API accounting
// (capacity.Account). With --report it compares each run's stream with the raw record
// (capacityReporter), writes its report in the events directory and the summary at --report.
// With --events-dir it streams each seed/scenario's records to <run_identity>.jsonl as the run
// emits them. Missing request inputs, a missing collected required-check course or missing required
// artifact references refuse stream emission, name each missing input with result incomplete and
// exit non-zero. Unknown or dirty simulator commits are refused before running. It reads no network.
func newCapacityRunCommand(stdout io.Writer) *cobra.Command {
	var f capacityRunFlags
	cmd := &cobra.Command{
		Use:   "run",
		Short: "run the capacity replay of a window in memory for each seed and scenario, and summarize each run, without network reads",
		Long: "Run the capacity replay of a window: the arrival manifest's copies through GitHub's merge queue on the\n" +
			"simulator's clock, with the recorded event sources, the selection of each event's runs, the runner pools and\n" +
			"the cancellation policy of the workload. recorded_schedule plays the record's runs and jobs at their recorded\n" +
			"times, each checked against its proven workflow revision, and fails where one would not have started;\n" +
			"simulated_historical and candidate run the simulated queue and jobs. Each seed and scenario is one run, with\n" +
			"a job model of its own. The run reads the window's own issues under the simulator's defaults for a run\n" +
			"that touches no issue: the daemon's admission rule `main` and the priority rule `rank`, with GitHub's merge\n" +
			"queue, `github-queue`. It prints each run's runs, jobs, peak occupancy of each pool and verdict, with\n" +
			"each reason a result is incomplete. With --events-dir it streams one <run_identity>.jsonl file per seed\n" +
			"and scenario as the run emits records. With --traces and the required request inputs given\n" +
			"with it, each trace is bound to the collected job its bindings file names, the request-input sidecar is\n" +
			"written before the runs, and each project job instance's traced requests are placed on the run's clock: at\n" +
			"the collected start plus each offset in recorded_schedule mode; otherwise an intrinsic request on the\n" +
			"instance's own clock and a state-driven one at the modeled wait or check post that makes it; none after a\n" +
			"cancelled instance's effective stop. Each budget's accounting follows: its counts, its busiest rolling hour\n" +
			"and reset windows against its primary limit, its content peaks, each missing contribution and its verdict\n" +
			"under the API budget's 80% criterion. Background callers play by their load relation at target load\n" +
			"(candidate under --multiplicity manifest) and as observed otherwise; a target-load run checks the reader\n" +
			"App's windows and, with --reader-report, writes the reader report before the runs. With --report and\n" +
			"--events-dir each run's stream is compared with the raw record in its mode and its report written to the\n" +
			"events directory as <run_identity>.report.json, and the summary of every stream at --report: fail where a\n" +
			"stream fails or, at target load, the reader report does; else incomplete where a stream is or has no\n" +
			"report, a target-load run wrote no reader report, or the evidence is diagnostic (no bindings file read, or\n" +
			"one naming another reader than the dedicated shared reader App); else pass. Without the request inputs\n" +
			"the command writes no stream or report, names each missing flag with result incomplete and exits non-zero.\n" +
			"A missing collected required-check course or required --manifest-ref/--contract-ref also refuses stream\n" +
			"emission, naming each missing input. An unknown or dirty simulator commit is refused before running.\n" +
			"In candidate mode each stream's baseline, the\n" +
			"simulated historical stream of the same seed and scenario under the historical workload's policies of the\n" +
			"same capacity input, with the recorded observations as its templates, is played beside it, and each\n" +
			"difference from it is explained by a change of the final implementation, the selected load or a\n" +
			"discrepancy simulated historical mode reported, or fails.",
		Args: noArguments,
		RunE: func(*cobra.Command, []string) error { return f.run(stdout) },
	}
	flags := cmd.Flags()
	flags.StringVar(&f.window, "window", "", "the window of the replay span")
	flags.StringVar(&f.capacityInput, "capacity-input", "", "the capacity input that capacity inputs wrote from the window")
	flags.StringVar(&f.manifest, "manifest", "", "the arrival manifest that capacity manifest drew over the window")
	flags.StringVar(&f.sources, "sources", "", "the event-source manifest that capacity sources wrote")
	flags.StringVar(&f.selectionInput, "selection-input", "", "the selection input that capacity selection-input wrote")
	flags.StringVar(&f.runnerPolicy, "runner-policy", "", "the runner policy that capacity policies wrote for the workload")
	flags.StringVar(&f.cancellationPolicy, "cancellation-policy", "", "the cancellation policy that capacity policies wrote for the workload")
	flags.StringVar(&f.mode, "mode", "", "recorded_schedule, simulated_historical or candidate")
	flags.StringVar(&f.multiplicity, "multiplicity", "", "one, each source's first copy, or manifest, every copy the arrival manifest holds")
	flags.StringVar(&f.workload, "workload", "", "historical, for the two historical modes, or the candidate's final head commit")
	flags.StringVar(&f.seeds, "seeds", "", "the seeds, a whole number, a range <from>-<to>, or a list of either separated by commas")
	flags.StringVar(&f.scenarios, "scenarios", "", "the copy conflict scenarios, a list of fitted, all_conflict and no_conflict separated by commas")
	f.requests.bind(flags)
	flags.StringVar(&f.manifestRef, "manifest-ref", "", "the arrival manifest artifact reference written in each stream header (arrival_manifest_ref)")
	flags.StringVar(&f.contractRef, "contract-ref", "", "the event contract artifact reference written in each stream header (contract_artifact_ref)")
	flags.StringVar(&f.report, "report", "", "the summary report of every stream's comparison with the raw record, written atomically (optional, with --events-dir)")
	flags.StringVar(&f.eventsDir, "events-dir", "", "the events directory, where each stream is written as <run_identity>.jsonl and, with --report, its report as <run_identity>.report.json")
	return cmd
}

// capacityRunFlags is what `capacity run` was given.
type capacityRunFlags struct {
	window, capacityInput, manifest, sources, selectionInput, runnerPolicy, cancellationPolicy string
	mode, multiplicity, workload, seeds, scenarios                                             string
	manifestRef, contractRef                                                                   string
	report, eventsDir                                                                          string
	requests                                                                                   capacityRequestFlags
}

// capacityRunInputs is what every run of one `capacity run` reads: the window, the capacity input,
// the arrival manifest and its copies, the event sources, the selection input and document, the
// two policies, the competing coverage, the recorded play of recorded-schedule mode, each fact the
// inputs lack, and the SHA-256 of each input file, which the run's identity names.
type capacityRunInputs struct {
	mode         sim.CapacityMode
	w            window.Window
	in           capacity.Inputs
	manifest     capacity.Manifest
	arrivals     []sim.CapacityArrival
	sources      capacity.EventSources
	filters      selection.SelectionInput
	doc          selection.Document
	runner       capacity.RunnerPolicy
	cancellation capacity.CancellationPolicy
	coverage     []sim.CompetitorCoverage
	play         capacity.RecordedPlay
	multiplicity bool
	gaps         []string
	requests     *capacityRequests
	digests      capacityRunDigests
	purpose      capacity.RunPurpose
	course       *capacity.RequiredCheckCourse
	manifestRef  string
	contractRef  string
}
type capacityRunDigests struct {
	window, input, manifest, sources, selectionInput, runner, cancellation string
}

func (f capacityRunFlags) run(stdout io.Writer) error {
	return f.play(stdout, nil)
}

// capacityCommit returns the simulator's commit, refusing an unknown or dirty build for a capacity
// run. No command-line flag may bypass this refusal.
func capacityCommit() (string, error) {
	commit := commitOf("")
	if commit == "" || commit == "unknown" || strings.HasSuffix(commit, "-dirty") {
		return "", fmt.Errorf("capacity run refuses an unknown or dirty simulator commit (%q): build from a clean commit", commit)
	}
	return commit, nil
}

// executableDigest returns the SHA-256 of the running executable (simulator_binary_digest).
func executableDigest() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("simulator_binary_digest: %w", err)
	}
	digest, err := fileDigest(exe)
	if err != nil {
		return "", fmt.Errorf("simulator_binary_digest: %w", err)
	}
	return digest, nil
}

// reentryModelDigest computes the canonical JSON SHA-256 of the fitted re-entry waits.
func reentryModelDigest(fits sim.ReEntryFits) (string, error) {
	type removalEntry struct {
		RemovalClass string  `json:"removal_class"`
		WaitsNS      []int64 `json:"waits_ns"`
	}
	type classEntry struct {
		Removals    []removalEntry `json:"removals"`
		SourceClass string         `json:"source_class"`
	}
	type repoEntry struct {
		Classes    []classEntry `json:"classes"`
		Repository string       `json:"repository"`
	}
	var doc []repoEntry
	for _, repo := range slices.Sorted(maps.Keys(fits)) {
		var classes []classEntry
		for _, cls := range slices.Sorted(maps.Keys(fits[repo])) {
			var removals []removalEntry
			for _, rem := range slices.Sorted(maps.Keys(fits[repo][cls])) {
				rawWaits := fits[repo][cls][rem]
				ns := make([]int64, len(rawWaits))
				for i, d := range rawWaits {
					ns[i] = int64(d)
				}
				removals = append(removals, removalEntry{RemovalClass: string(rem), WaitsNS: ns})
			}
			classes = append(classes, classEntry{Removals: removals, SourceClass: string(cls)})
		}
		doc = append(doc, repoEntry{Classes: classes, Repository: repo})
	}
	return capacity.DocumentDigest(doc)
}

// buildRunInputs constructs event-contract v19's canonical immutable input manifest shared by both
// the event stream writer and the stream report writer.
func buildRunInputs(f capacityRunFlags, c capacityRunInputs, commit, binDigest, reentryDigest string, conflictDigest *string) (capacity.RunInputs, error) {
	repo := c.manifest.Sources[0].Repository
	apiProjection := compare.APIProjectionFull
	if _, notReq := c.missingInputs(); notReq {
		apiProjection = compare.APIProjectionNotRequested
	}
	pools := make([]capacity.StreamPool, 0, len(c.runner.Pools))
	for _, p := range c.runner.Pools {
		if p.Status != capacity.PolicyComplete {
			continue
		}
		occDigest, err := capacity.DocumentDigest(p.CompetingOccupancy)
		if err != nil {
			return capacity.RunInputs{}, fmt.Errorf("pool %s competing occupancy digest: %w", p.PoolID, err)
		}
		pools = append(pools, capacity.StreamPool{
			Capacity:                 p.Capacity,
			CompetingOccupancyDigest: occDigest,
			PoolID:                   p.PoolID,
			Repositories:             slices.Clone(p.Repositories),
		})
	}
	workflowInputDigest := ""
	if facts := c.in.Selection[repo]; facts != nil {
		workflowInputDigest = facts.WorkflowInputDigest
	}
	in := capacity.RunInputs{
		APIProjection:             apiProjection,
		ArrivalManifestDigest:     c.digests.manifest,
		ArrivalManifestRef:        f.manifestRef,
		ArrivalMultiplicity:       f.multiplicity,
		CancellationPolicyDigest:  c.digests.cancellation,
		CohortEnd:                 c.manifest.CohortEnd.UTC(),
		CohortFrom:                c.manifest.CohortFrom.UTC(),
		ConflictModelDigest:       conflictDigest,
		ContractArtifactRef:       f.contractRef,
		ContractContentDigest:     capacity.ContractContentDigest,
		EventSourceManifestDigest: c.digests.sources,
		FlakeScenario:             "off",
		Mode:                      string(c.mode),
		Pools:                     pools,
		RecordedWindowDigest:      c.digests.window,
		ReentryModelDigest:        reentryDigest,
		Repository:                repo,
		RuleIDs:                   capacity.RuleIDs{Admission: capacityAdmission, Merge: capacityMerge, Priority: capacityPriority},
		RunPurpose:                string(c.purpose),
		RunnerInputDigest:         c.digests.input,
		RunnerPolicyDigest:        c.digests.runner,
		SchemaVersion:             capacity.StreamSchemaVersion,
		SelectionInputDigest:      c.digests.selectionInput,
		SimulationEnd:             c.w.End().UTC(),
		SimulationFrom:            c.w.From.UTC(),
		SimulatorBinaryDigest:     binDigest,
		SimulatorCommit:           commit,
		TimeUnit:                  "ns",
		WorkflowInputDigest:       workflowInputDigest,
		WorkloadRevision:          f.workload,
	}
	if c.course != nil {
		digest := c.course.Digest
		in.RequiredCheckManifestDigest = &digest
	}
	if q := c.requests; q != nil {
		in.BackgroundManifestDigest = new(q.backgroundDigest)
		in.ResourceLimitManifestDigest = new(q.limitsDigest)
		in.RequestInputDigest = new(q.requestInputDigest)
		in.TracesWorkloadHead = capacity.TracesWorkloadHead(string(c.mode), f.workload)
	}
	return in, nil
}

// play runs `capacity run` with an optional required-check course (always nil from the CLI until
// the window carries the collected course; tests may pass a fixture course in process).
func (f capacityRunFlags) play(stdout io.Writer, course *capacity.RequiredCheckCourse) error {
	for _, field := range []struct{ flag, value string }{{"--window", f.window}, {"--capacity-input", f.capacityInput}, {"--manifest", f.manifest},
		{"--sources", f.sources}, {"--selection-input", f.selectionInput}, {"--runner-policy", f.runnerPolicy},
		{"--cancellation-policy", f.cancellationPolicy}, {"--mode", f.mode}, {"--multiplicity", f.multiplicity}, {"--workload", f.workload},
		{"--seeds", f.seeds}, {"--scenarios", f.scenarios}} {
		if field.value == "" {
			return usageError{fmt.Errorf("%s is required", field.flag)}
		}
	}
	if err := f.requests.check(); err != nil {
		return err
	}
	if f.report != "" && f.eventsDir == "" {
		return usageError{errors.New("--report and --events-dir are given together: each stream's report is written in the events directory, and the summary at --report")}
	}
	word, err := capacity.ParseMode(f.mode)
	if err != nil {
		return usageError{fmt.Errorf("--mode: %w", err)}
	}
	mode := sim.CapacityMode(word)
	historical := mode != sim.ModeCandidate
	switch {
	case f.multiplicity != multiplicityOne && f.multiplicity != multiplicityManifest:
		return usageError{fmt.Errorf("--multiplicity %q is neither %s nor %s", f.multiplicity, multiplicityOne, multiplicityManifest)}
	case historical && f.workload != selection.WorkloadHistorical:
		return usageError{fmt.Errorf("--workload %q: a %s run plays the historical workflows, --workload %s", f.workload, mode, selection.WorkloadHistorical)}
	case !historical && f.workload == selection.WorkloadHistorical:
		return usageError{fmt.Errorf("--workload: a %s run plays the candidate's final head, which --workload names", mode)}
	}
	seeds, err := seedsNamed(f.seeds, 0)
	if err != nil {
		return usageError{err}
	}
	scenarios, err := scenariosNamed(f.scenarios)
	if err != nil {
		return usageError{err}
	}
	commit, err := capacityCommit()
	if err != nil {
		return err
	}
	binDigest, err := executableDigest()
	if err != nil {
		return err
	}
	inputs, err := f.read(mode, capacity.PurposeCapacity)
	if err != nil {
		return err
	}
	inputs.course, inputs.manifestRef, inputs.contractRef = course, f.manifestRef, f.contractRef
	fmt.Fprintf(stdout, "mode: %s\nworkload: %s\nmultiplicity: %s, %d arrivals\nspan: %s to %s\nrules: %s, %s, %s\n", mode, f.workload, f.multiplicity,
		len(inputs.arrivals), inputs.w.From.UTC().Format(time.RFC3339), inputs.w.End().UTC().Format(time.RFC3339), capacityAdmission, capacityMerge, capacityPriority)
	missing, _ := inputs.missingInputs()
	if err := inputs.requests.printHeader(stdout, f.workload, missing); err != nil {
		return err
	}
	if len(missing) > 0 {
		fmt.Fprintf(stdout, "result: incomplete\nstream: not written\nmissing inputs: %s\n", strings.Join(missing, ", "))
		return fmt.Errorf("capacity run incomplete: missing required request inputs (%s); no stream or stream report written", strings.Join(missing, ", "))
	}
	reentryDigest, err := reentryModelDigest(sim.FitReEntry(inputs.w))
	if err != nil {
		return err
	}
	var conflictDigest *string
	if mode != sim.ModeRecordedSchedule {
		d, err := capacity.DocumentDigest(sim.FitConflicts(sim.WindowStretches(inputs.w)))
		if err != nil {
			return err
		}
		conflictDigest = &d
	}
	baseIdentity, err := buildRunInputs(f, inputs, commit, binDigest, reentryDigest, conflictDigest)
	if err != nil {
		return err
	}
	var blockers []string
	if course == nil {
		blockers = append(blockers, "required_check_manifest: not collected")
	}
	if f.eventsDir != "" {
		if f.manifestRef == "" {
			blockers = append(blockers, "arrival_manifest_ref (--manifest-ref): not given")
		}
		if f.contractRef == "" {
			blockers = append(blockers, "contract_artifact_ref (--contract-ref): not given")
		}
		if len(baseIdentity.Pools) == 0 {
			blockers = append(blockers, "pools: not collected")
		}
		if baseIdentity.WorkflowInputDigest == "" {
			blockers = append(blockers, "workflow_input_digest: not collected")
		}
	}
	if f.eventsDir != "" && len(blockers) == 0 {
		if err := os.MkdirAll(f.eventsDir, 0o755); err != nil {
			return fmt.Errorf("--events-dir: %w", err)
		}
	}
	var reports *capacityReporter
	if f.report != "" {
		if reports, err = newCapacityReporter(f, inputs, baseIdentity); err != nil {
			return err
		}
	}
	var streamIncomplete []string
	for _, seed := range seeds {
		for _, scenario := range scenarios {
			idInputs := baseIdentity
			idInputs.Seed, idInputs.CopyConflictScenario = strconv.FormatUint(seed, 10), string(scenario)
			tally := newRunTally()
			played := inputs.requests.played()
			sinks := []sim.EventSink{tally}
			if played != nil {
				sinks = append(sinks, played)
			}
			var reader *compare.StreamReader
			if reports != nil {
				reader = compare.NewStreamReader(string(inputs.mode), inputs.w.From, inputs.w.End())
				sinks = append(sinks, reader)
			}
			var writer *events.Writer
			if f.eventsDir != "" && len(blockers) == 0 {
				if writer, err = events.NewWriter(f.eventsDir, idInputs); err != nil {
					return err
				}
				sinks = append(sinks, writer)
			}
			report, contributions, err := inputs.runOnce(seed, scenario, played, sinks...)
			if err != nil {
				if writer != nil {
					return errors.Join(err, writer.Abort())
				}
				return err
			}
			if writer != nil {
				res, err := writer.Close()
				if err != nil {
					return err
				}
				if len(res.Missing) > 0 {
					var parts []string
					for _, m := range res.Missing {
						parts = append(parts, m.String())
					}
					msg := fmt.Sprintf("seed %d scenario %s (%s): %s", seed, scenario, res.Identity, strings.Join(parts, "; "))
					streamIncomplete = append(streamIncomplete, msg)
					fmt.Fprintf(stdout, "  stream: not written (incomplete: %s)\n", strings.Join(parts, "; "))
				} else {
					fmt.Fprintf(stdout, "  stream: %s, %d events\n", events.StreamFile(res.Identity), res.Records)
				}
			}
			printCapacityRun(stdout, seed, scenario, tally, report, inputs.gaps)
			placed, err := inputs.requests.place(contributions, played, report.Incomplete, inputs.gaps)
			if err != nil {
				return err
			}
			inputs.requests.printRun(stdout, placed)
			if reports != nil {
				if err := reports.add(stdout, seed, scenario, reader, placed); err != nil {
					return err
				}
			}
		}
	}
	if reports != nil {
		if err := reports.finish(stdout); err != nil {
			return err
		}
	}
	if len(blockers) > 0 {
		fmt.Fprintf(stdout, "result: incomplete\nstream: not written\n")
		for _, b := range blockers {
			fmt.Fprintf(stdout, "missing input: %s\n", b)
		}
		return fmt.Errorf("capacity run incomplete: no capacity stream written (%s)", strings.Join(blockers, "; "))
	}
	if len(streamIncomplete) > 0 {
		fmt.Fprintf(stdout, "result: incomplete\nstream: not written\n")
		return fmt.Errorf("capacity run incomplete: %s", strings.Join(streamIncomplete, "; "))
	}
	return nil
}

// scenariosNamed is the copy conflict scenarios a comma list names, each once.
func scenariosNamed(text string) ([]sim.CopyScenario, error) {
	known := []sim.CopyScenario{sim.CopyScenarioFitted, sim.CopyScenarioAllConflict, sim.CopyScenarioNoConflict}
	var out []sim.CopyScenario
	for part := range strings.SplitSeq(text, ",") {
		scenario := sim.CopyScenario(strings.TrimSpace(part))
		switch {
		case !slices.Contains(known, scenario):
			return nil, fmt.Errorf("--scenarios %q: %q is none of %s, %s and %s", text, part, known[0], known[1], known[2])
		case slices.Contains(out, scenario):
			return nil, fmt.Errorf("--scenarios %q names %s twice", text, scenario)
		}
		out = append(out, scenario)
	}
	return out, nil
}

// read reads each input strictly, holds them to one another and the arrival manifest to the
// population of the run's purpose (capacity.Manifest.ValidatePopulation), and prepares what every
// run reads. `capacity run` is the capacity purpose; the performance purposes' wrappers give theirs.
func (f capacityRunFlags) read(mode sim.CapacityMode, purpose capacity.RunPurpose) (capacityRunInputs, error) {
	out := capacityRunInputs{mode: mode, multiplicity: f.multiplicity == multiplicityManifest, purpose: purpose}
	w, windowDigest, err := window.Read(f.window, "")
	if err != nil {
		return out, err
	}
	in, inputDigest, err := capacity.ReadInputs(f.capacityInput, "")
	if err != nil {
		return out, err
	}
	m, manifestDigest, err := capacity.ReadManifest(f.manifest)
	if err != nil {
		return out, err
	}
	sources, sourcesDigest, err := capacity.ReadEventSources(f.sources)
	if err != nil {
		return out, err
	}
	filters, filtersDigest, err := selection.ReadSelectionInput(f.selectionInput)
	if err != nil {
		return out, err
	}
	runner, runnerDigest, err := capacity.ReadRunnerPolicy(f.runnerPolicy)
	if err != nil {
		return out, err
	}
	cancellation, cancellationDigest, err := capacity.ReadCancellationPolicy(f.cancellationPolicy)
	if err != nil {
		return out, err
	}
	switch {
	case in.WindowDigest != windowDigest:
		return out, fmt.Errorf("the capacity input was built from the window %s, not this one (%s)", in.WindowDigest, windowDigest)
	case m.WindowDigest != windowDigest:
		return out, fmt.Errorf("the arrival manifest was drawn over the window %s, not this one (%s)", m.WindowDigest, windowDigest)
	case runner.CapacityInputDigest != inputDigest || runner.Workload != f.workload:
		return out, fmt.Errorf("the runner policy is of the capacity input %s and the workload %q, not of this input (%s) and %q", runner.CapacityInputDigest, runner.Workload, inputDigest, f.workload)
	case cancellation.CapacityInputDigest != inputDigest || cancellation.Workload != f.workload:
		return out, fmt.Errorf("the cancellation policy is of the capacity input %s and the workload %q, not of this input (%s) and %q", cancellation.CapacityInputDigest, cancellation.Workload, inputDigest, f.workload)
	}
	if err := m.ValidatePopulation(capacity.PopulationContext{Purpose: purpose, Repository: m.Sources[0].Repository, CohortFrom: m.CohortFrom, CohortEnd: m.CohortEnd}); err != nil {
		return out, err
	}
	if err := sources.AccountsFor(w, windowDigest, in, inputDigest); err != nil {
		return out, err
	}
	doc, gaps, err := selectionDocument(in, filters, f.workload)
	if err != nil {
		return out, err
	}
	out.w, out.in, out.manifest, out.sources, out.filters, out.doc, out.runner, out.cancellation = w, in, m, sources, filters, doc, runner, cancellation
	out.digests = capacityRunDigests{window: windowDigest, input: inputDigest, manifest: manifestDigest, sources: sourcesDigest, selectionInput: filtersDigest,
		runner: runnerDigest, cancellation: cancellationDigest}
	out.arrivals = jobs.ArrivalsOf(m, out.multiplicity)
	if out.requests, err = f.requests.read(out.requestRun(), f.workload, in, cancellation); err != nil {
		return out, err
	}
	out.settle(gaps)
	if mode == sim.ModeRecordedSchedule {
		if out.play, err = capacity.RecordedSchedule(in, doc, w.From, w.End()); err != nil {
			return out, err
		}
	}
	return out, nil
}

// missingInputs is the request inputs a run was not given, which a capacity-purpose run names in
// its API group, its api_projection full all the same since missing capacity evidence is never
// relabelled not_requested; and whether its api_projection is not_requested: a performance
// purpose's run given no request inputs.
func (c capacityRunInputs) missingInputs() ([]string, bool) {
	switch {
	case c.requests != nil:
		return nil, false
	case c.purpose.Performance():
		return nil, true
	}
	return []string{"--traces", "--trace-bindings", "--trace-reference", "--background", "--limits", "--request-input-out", "--recorded-observations",
		"--recorded-observation-bindings", "--recorded-reference"}, false
}

// requestRun is what the accounting of each of the inputs' runs reads beside its records.
func (c capacityRunInputs) requestRun() requestRun {
	return requestRun{mode: string(c.mode), target: capacity.TargetLoad(string(c.mode), c.multiplicity), from: c.w.From, end: c.w.End(), cohortFrom: c.manifest.CohortFrom,
		cohortEnd: c.manifest.CohortEnd, arrivals: c.arrivals}
}

// settle gathers each fact the inputs lack, the selection's gaps given first, and the competing
// coverage of the runner policy's pools and the event sources' schedules.
func (c *capacityRunInputs) settle(selectionGaps []string) {
	c.gaps = slices.Clone(selectionGaps)
	for _, gap := range c.sources.Gaps() {
		c.gaps = append(c.gaps, "event sources: "+gap.Repository+" "+gap.Subject+": "+gap.Reason)
	}
	for _, gap := range c.runner.Incomplete {
		c.gaps = append(c.gaps, "runner policy: "+gap.Repository+" "+gap.Subject+": "+gap.Reason)
	}
	for _, gap := range c.cancellation.Incomplete {
		c.gaps = append(c.gaps, "cancellation policy: "+gap.Repository+" "+gap.Subject+": "+gap.Reason)
	}
	c.coverage = jobs.CoverageOf(c.runner)
	for _, src := range c.sources.Sources {
		if src.SourceKind == nil || *src.SourceKind != capacity.SourceSchedule {
			continue
		}
		// A schedule's record is the capacity input's runs, read over the input's reach, where the
		// source holds every event of the class; else its record covers no part of the span.
		coverage := sim.CompetitorCoverage{Competitor: src.SourceID, Kind: sim.CompetitorSchedule}
		if src.CoverageComplete {
			coverage.From, coverage.End = c.in.From, c.in.End
		}
		c.coverage = append(c.coverage, coverage)
	}
}

// selectionDocument is the selection of each recorded event of in under workload: the
// repositories whose prepared selection facts the input holds are selected as `capacity select`
// selects them (selection.SelectRecorded), and each recorded run of a project repository whose
// facts it lacks is incomplete, which names it, never selected from a guess; such a repository is
// named among the gaps.
func selectionDocument(in capacity.Inputs, filters selection.SelectionInput, workload string) (selection.Document, []string, error) {
	prepared := map[string]*raw.CapacityRepository{}
	var gaps []string
	var unselected []selection.EventSelection
	for _, repo := range slices.Sorted(maps.Keys(in.Repositories)) {
		r := in.Repositories[repo]
		if r == nil || r.Coverage == nil || r.Coverage.OccupancyOnly {
			continue
		}
		if in.Selection[repo] != nil {
			prepared[repo] = r
			continue
		}
		reason := "the capacity input holds no prepared selection facts of " + repo + " (capacity inputs with its clone prepares them), so its runs' selection is incomplete"
		gaps = append(gaps, reason)
		for _, run := range r.Runs {
			unselected = append(unselected, selection.EventSelection{Repository: repo, Event: run.Event, HeadSHA: run.HeadSHA, HeadBranch: run.HeadBranch,
				Created: run.Created.Truncate(time.Second), Status: selection.StatusIncomplete,
				Runs: []selection.RunSelection{{Run: run.ID, Attempt: run.Attempt, Workflow: run.Path, Status: selection.StatusIncomplete, Reason: reason}}})
		}
	}
	doc, err := selection.SelectRecorded(prepared, in.Selection, filters, workload)
	if err != nil {
		return selection.Document{}, nil, err
	}
	doc.Events = append(doc.Events, unselected...)
	return doc, gaps, nil
}

// runOnce is one capacity run of the inputs at seed under scenario, with a job model of its own:
// recorded-schedule mode's playback of the recorded play, or a simulated mode's job model over the
// templates, outcome fits, pools and bound event sources of the inputs. Each of sinks takes the
// run's records as the run makes them; the report keeps none. When request inputs are present,
// traced requests and background API activity are scheduled on sim.Run's clock and the returned
// trace contributions carry the exact requests read back from the emission seam through played.
func (c capacityRunInputs) runOnce(seed uint64, scenario sim.CopyScenario, played *jobs.Played, sinks ...sim.EventSink) (*sim.CapacityReport, []capacity.TraceContribution, error) {
	opts := sim.Options{Admission: capacityAdmission, Merge: capacityMerge, Priority: capacityPriority, Seed: seed,
		Capacity: &sim.CapacityOptions{Mode: c.mode, Arrivals: c.arrivals, Scenario: scenario, ReEntry: sim.FitReEntry(c.w), Coverage: c.coverage, Events: sinks}}
	var extra []string
	var recModel *jobs.Recorded
	var simModel *jobs.Model
	if c.mode == sim.ModeRecordedSchedule {
		recModel = jobs.NewRecorded(c.play).WithPools(c.runner.Pools).WithWindow(c.w.From, c.w.End())
		if c.requests != nil {
			recModel.WithRequests(&c.requests.templates, c.requests.keep, c.requests.backgroundSchedule(), c.requests.limitsDigest)
		}
		opts.Capacity.Jobs = recModel
	} else {
		templates, gaps, err := capacity.JobTemplates(c.in)
		if err != nil {
			return nil, nil, err
		}
		pools, poolGaps := jobs.PoolsOf(c.runner, c.in)
		bound, err := jobs.Binding{Mode: c.mode, Inputs: c.in, Sources: c.sources, Document: c.doc, Arrivals: c.arrivals, Pools: pools,
			From: c.w.From, End: c.w.End(), Multiplicity: c.multiplicity}.Bind()
		if err != nil {
			return nil, nil, err
		}
		cancellation := c.cancellation
		cfg := jobs.Config{Mode: c.mode, Course: c.course, Pools: bound.Pools, Runs: bound.Runs, Merged: bound.Merged,
			Durations: jobs.RecordedDurations(templates), Outcomes: jobs.NewFittedOutcomes(capacity.OutcomeCounts(c.in, c.cancellation)),
			Triggered: bound.Triggered, Cancellation: &cancellation}
		if c.requests != nil {
			cfg.Traces, cfg.TraceKeep, cfg.Background, cfg.LimitsDigest = &c.requests.templates, c.requests.keep, c.requests.backgroundSchedule(), c.requests.limitsDigest
		}
		simModel, err = jobs.New(cfg)
		if err != nil {
			return nil, nil, err
		}
		conflicts := sim.FitConflicts(sim.WindowStretches(c.w))
		opts.Capacity.Jobs, opts.Capacity.Conflicts = simModel, &conflicts
		for _, gap := range gaps {
			extra = append(extra, "job templates: "+gap.Repository+" "+gap.Subject+": "+gap.Reason)
		}
		for _, gap := range poolGaps {
			extra = append(extra, "pools: "+gap.Subject+": "+gap.Reason)
		}
		extra = append(extra, bound.Gaps...)
	}
	got, err := sim.Run(c.w, opts)
	if err != nil {
		return nil, nil, err
	}
	if simModel != nil && simModel.Err() != nil {
		return nil, nil, simModel.Err()
	}
	got.Capacity.Incomplete = append(got.Capacity.Incomplete, extra...)
	var contributions []capacity.TraceContribution
	if played != nil {
		switch {
		case recModel != nil:
			contributions = recModel.Contributions(played.EmittedRequests())
		case simModel != nil:
			contributions = simModel.Contributions(played.EmittedRequests())
		}
	}
	return got.Capacity, contributions, nil
}

// historicalBaseline is what the baseline of a candidate run's reports plays (task cr-compare,
// candidate mode): the simulated historical mode of the same window, inputs, seeds and scenarios at
// the recorded load, under the historical workload's selection document (doc, with its gaps) and
// the runner and cancellation policies `capacity policies --workload historical` writes of the same
// capacity input, background manifest and canceller caller, its replay templates the recorded
// observations, as the historical modes read them (none where none were given).
func (c capacityRunInputs) historicalBaseline(doc selection.Document, gaps []string) (capacityRunInputs, error) {
	out := c
	out.mode, out.multiplicity, out.doc = sim.ModeSimulatedHistorical, false, doc
	out.arrivals = jobs.ArrivalsOf(c.manifest, false)
	var background *string
	var extra capacity.PolicyInputs
	if q := c.requests; q != nil {
		background = &q.backgroundDigest
		extra.Background, extra.BackgroundDigest, extra.Traces = &q.background, background, q.recorded
		if c.cancellation.CancellerCaller != nil {
			extra.CancellerCaller = *c.cancellation.CancellerCaller
		}
	}
	producer := commitOf("")
	var err error
	if out.runner, err = capacity.BuildRunnerPolicy(c.in, c.digests.input, background, selection.WorkloadHistorical, producer); err != nil {
		return out, fmt.Errorf("the baseline's runner policy: %w", err)
	}
	if out.cancellation, err = capacity.BuildCancellationPolicy(c.in, c.digests.input, extra, selection.WorkloadHistorical, producer); err != nil {
		return out, fmt.Errorf("the baseline's cancellation policy: %w", err)
	}
	out.requests = c.requests.historical(out.requestRun(), out.cancellation)
	out.settle(gaps)
	return out, nil
}

// atRecordedLoad is the inputs' runs at the recorded load: each source's first copy alone, its
// request inputs accounted at that load.
func (c capacityRunInputs) atRecordedLoad() capacityRunInputs {
	out := c
	out.multiplicity = false
	out.arrivals = jobs.ArrivalsOf(c.manifest, false)
	out.requests = c.requests.at(out.requestRun())
	return out
}

// stream runs the inputs once at seed under scenario and reads the run as the comparison reads a
// stream, as it makes its records: its records, its traced requests and its accounting.
func (c capacityRunInputs) stream(seed uint64, scenario sim.CopyScenario) (compare.Stream, error) {
	reader := compare.NewStreamReader(string(c.mode), c.w.From, c.w.End())
	sinks := []sim.EventSink{reader}
	played := c.requests.played()
	if played != nil {
		sinks = append(sinks, played)
	}
	report, contributions, err := c.runOnce(seed, scenario, played, sinks...)
	if err != nil {
		return compare.Stream{}, err
	}
	placed, err := c.requests.place(contributions, played, report.Incomplete, c.gaps)
	if err != nil {
		return compare.Stream{}, err
	}
	return reader.Stream(placed.contributions, placed.accounting), nil
}

// capacityReporter is `capacity run --report <file> --events-dir <dir>`: the comparison of each
// stream the run emits with the raw record (task cr-compare), written as its
// `<run_identity>.report.json` in the events directory, and the summary of them at <file>. In
// candidate mode each stream's baseline, the simulated historical stream of the same seed and
// scenario, is played and compared with the record beside it, and, at the target load, the
// candidate's own stream at the recorded load; each runner pool of the policy holds every start to
// its capacity. It holds each stream's summary entry alone, never a stream.
type capacityReporter struct {
	inputs       capacityRunInputs
	workload     string
	compare      compare.Inputs
	baseline     *capacityRunInputs
	baselineWith compare.Inputs
	recordedLoad *capacityRunInputs
	pools        map[string]int
	policies     *compare.BaselinePolicies
	identity     capacity.RunInputs
	dir, summary string
	entries      []compare.SummaryStream
	captures     []compare.Capture
}

// newCapacityReporter prepares the reports of the run of c: the events directory, the comparison's
// inputs (the historical selection document; the replay templates and the recorded observations,
// each with its raw reference file read by the comparison's own strict decoder), the captures of
// the bindings files, the identity of the run's streams, and in candidate mode the baseline's inputs.
func newCapacityReporter(f capacityRunFlags, c capacityRunInputs, baseIdentity capacity.RunInputs) (*capacityReporter, error) {
	if err := os.MkdirAll(f.eventsDir, 0o755); err != nil {
		return nil, fmt.Errorf("--events-dir: %w", err)
	}
	r := &capacityReporter{inputs: c, workload: f.workload, dir: f.eventsDir, summary: f.report, pools: map[string]int{}, identity: baseIdentity}
	historical, gaps := c.doc, c.gaps
	if c.mode == sim.ModeCandidate {
		var err error
		if historical, gaps, err = selectionDocument(c.in, c.filters, selection.WorkloadHistorical); err != nil {
			return nil, err
		}
	}
	r.compare = compare.Inputs{Capacity: c.in, Selection: historical}
	r.compare.MissingInputs, r.compare.APINotRequested = c.missingInputs()
	var recorded *compare.Observations
	if q := c.requests; q != nil {
		templates, err := observationsOf(q.templates, f.requests.traceReference)
		if err != nil {
			return nil, err
		}
		r.compare.Templates, r.compare.Background, r.compare.Limits = templates, q.background, q.limits
		r.captures = append(r.captures, compare.CaptureOf(compare.CaptureTraces, q.templates.Bindings))
		if q.recorded != nil {
			o, err := observationsOf(*q.recorded, f.requests.recordedReference)
			if err != nil {
				return nil, err
			}
			recorded, r.compare.Recorded = &o, &o
			r.captures = append(r.captures, compare.CaptureOf(compare.CaptureRecordedObservations, q.recorded.Bindings))
		}
	}
	if c.mode != sim.ModeCandidate {
		return r, nil
	}
	for _, p := range c.runner.Pools {
		if p.Status == capacity.PolicyComplete {
			r.pools[p.PoolID] = p.Capacity
		}
	}
	baseline, err := c.historicalBaseline(historical, gaps)
	if err != nil {
		return nil, err
	}
	r.baseline = &baseline
	runnerDigest, err := capacity.DocumentDigest(baseline.runner)
	if err != nil {
		return nil, err
	}
	cancellationDigest, err := capacity.DocumentDigest(baseline.cancellation)
	if err != nil {
		return nil, err
	}
	r.policies = &compare.BaselinePolicies{CancellationPolicyDigest: cancellationDigest, Mode: string(sim.ModeSimulatedHistorical), RunnerPolicyDigest: runnerDigest,
		Workload: selection.WorkloadHistorical}
	r.baselineWith = compare.Inputs{Capacity: c.in, Selection: historical, Background: r.compare.Background, Limits: r.compare.Limits}
	r.baselineWith.MissingInputs, r.baselineWith.APINotRequested = baseline.missingInputs()
	if c.requests != nil && baseline.requests == nil {
		// The baseline's replay templates are the recorded observations, which were not given.
		r.baselineWith.MissingInputs = []string{"--recorded-observations", "--recorded-observation-bindings", "--recorded-reference"}
	}
	if recorded != nil {
		r.baselineWith.Templates, r.baselineWith.Recorded = *recorded, recorded
	}
	if capacity.TargetLoad(string(c.mode), c.multiplicity) {
		at := c.atRecordedLoad()
		r.recordedLoad = &at
	}
	return r, nil
}

// observationsOf is a bound trace set's manifest and bindings file with the raw reference file at
// path, read by the comparison's strict decoder and held to them (compare.Pair).
func observationsOf(set capacity.TraceSet, path string) (compare.Observations, error) {
	reference, err := compare.ReadReference(path)
	if err != nil {
		return compare.Observations{}, err
	}
	return compare.Pair(set.Manifest, set.Bindings, reference)
}

// add compares the run of seed and scenario (its records as reader read them, with its placed
// requests) with the raw record, in candidate mode beside its baseline, writes its report in the
// events directory and prints its file and verdict.
func (r *capacityReporter) add(stdout io.Writer, seed uint64, scenario sim.CopyScenario, reader *compare.StreamReader, placed placedRun) error {
	c := r.inputs
	stream := reader.Stream(placed.contributions, placed.accounting)
	in := r.compare
	if r.baseline != nil {
		baseline, err := r.baseline.stream(seed, scenario)
		if err != nil {
			return fmt.Errorf("the baseline of seed %d, scenario %s: %w", seed, scenario, err)
		}
		compared, err := compare.Compare(r.baselineWith, baseline)
		if err != nil {
			return fmt.Errorf("the baseline of seed %d, scenario %s: %w", seed, scenario, err)
		}
		candidate := &compare.Candidate{Head: r.workload, Selection: c.doc, Baseline: baseline, BaselineReport: compared,
			Target: capacity.TargetLoad(string(c.mode), c.multiplicity), Pools: r.pools, Policies: r.policies}
		if r.recordedLoad != nil {
			at, err := r.recordedLoad.stream(seed, scenario)
			if err != nil {
				return fmt.Errorf("the recorded load of seed %d, scenario %s: %w", seed, scenario, err)
			}
			candidate.RecordedLoad = &at
		}
		in.Candidate = candidate
		fmt.Fprintf(stdout, "  baseline: %s at the recorded load, verdict %s\n", sim.ModeSimulatedHistorical, compared.Verdict)
	}
	compared, err := compare.Compare(in, stream)
	if err != nil {
		return err
	}
	identity := r.identity
	identity.Seed, identity.CopyConflictScenario = strconv.FormatUint(seed, 10), string(scenario)
	id, err := capacity.RunIdentity(identity)
	if err != nil {
		return err
	}
	doc := compare.StreamReportOf(compare.Emitted{RunIdentity: id, Seed: seed, Scenario: string(scenario)}, in, stream, compared)
	file, err := compare.WriteStreamReport(r.dir, doc)
	if err != nil {
		return err
	}
	entry := doc.Entry(file)
	r.entries = append(r.entries, entry)
	fmt.Fprintf(stdout, "  report: %s, verdict %s, %d failing rows, %d rows not compared\n", file, doc.Verdict, entry.FailingRows, entry.IncompleteRows)
	printReasons(stdout, "  ", "failing row", entry.Failing)
	return nil
}

// finish writes the summary of every stream's report at --report and prints its digest, its
// verdict and evidence, and the first of its reasons.
func (r *capacityReporter) finish(stdout io.Writer) error {
	q := r.inputs.requests
	_, notRequested := r.inputs.missingInputs()
	in := compare.SummaryInputs{Mode: string(r.inputs.mode), APINotRequested: notRequested, Streams: r.entries, Captures: r.captures, Baseline: r.policies}
	if q != nil {
		in.ReaderWindows, in.ReaderReport = q.run.target, q.readerReportDoc
	}
	s, err := compare.Summarize(in)
	if err != nil {
		return err
	}
	digest, err := compare.WriteSummary(r.summary, s)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "summary: %s\nsummary verdict: %s, evidence %s, %d streams\n", digest, s.Verdict, s.Evidence, len(s.Streams))
	printReasons(stdout, "", "summary reason", s.Reasons)
	return nil
}

// runTally counts what one run's summary prints as the run makes its records (sim.EventSink): the
// runs and job instances it started, the competing repositories' recorded jobs apart, and the
// peak occupancy of each pool.
type runTally struct {
	runs, started, competing int
	running, peak            map[string]int
}

func newRunTally() *runTally { return &runTally{running: map[string]int{}, peak: map[string]int{}} }

// Begin counts nothing of the run's start.
func (t *runTally) Begin(sim.CapacityStart) {}

// Event counts one record.
func (t *runTally) Event(ev sim.CapacityEvent) {
	switch {
	case ev.Kind == sim.EventWorkflowCreated:
		t.runs++
	case ev.Kind == sim.EventJobStarted && ev.Job != nil:
		if ev.Job.Attempt == "" {
			t.competing++
		} else {
			t.started++
		}
		pool := cmp.Or(ev.Job.Pool, "recorded runners")
		t.running[pool]++
		t.peak[pool] = max(t.peak[pool], t.running[pool])
	case ev.Kind == sim.EventJobEnded && ev.Job != nil && ev.Job.SlotReleased:
		t.running[cmp.Or(ev.Job.Pool, "recorded runners")]--
	}
}

// printCapacityRun writes one run's summary: its seed and scenario, the runs and job instances it
// started (the competing repositories' recorded jobs apart), the peak occupancy of each pool, and
// its verdict, complete, or incomplete with the count of its reasons and each of the first of
// them, the inputs' own gaps first.
func printCapacityRun(stdout io.Writer, seed uint64, scenario sim.CopyScenario, tally *runTally, report *sim.CapacityReport, gaps []string) {
	fmt.Fprintf(stdout, "run: seed %d, scenario %s\n  runs: %d\n  jobs: %d started, %d competing recorded jobs\n", seed, scenario, tally.runs, tally.started, tally.competing)
	for _, pool := range slices.Sorted(maps.Keys(tally.peak)) {
		fmt.Fprintf(stdout, "  peak occupancy: %s %d\n", pool, tally.peak[pool])
	}
	reasons := append(slices.Clone(gaps), report.Incomplete...)
	if len(reasons) == 0 {
		fmt.Fprintf(stdout, "  verdict: complete\n")
		return
	}
	fmt.Fprintf(stdout, "  verdict: incomplete, %d reasons\n", len(reasons))
	for _, reason := range reasons[:min(len(reasons), shownReasons)] {
		fmt.Fprintf(stdout, "  reason: %s\n", reason)
	}
	if len(reasons) > shownReasons {
		fmt.Fprintf(stdout, "  reasons not shown: %d more\n", len(reasons)-shownReasons)
	}
}
