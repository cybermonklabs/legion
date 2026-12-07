package main

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity"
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
// [--traces <file> --trace-bindings <file> --trace-reference <file> --background <file> --limits
// <file> --request-input-out <file> [--recorded-observations <file> --recorded-observation-bindings
// <file> --recorded-reference <file>] [--reader-report <file>]]`: it reads each input strictly and
// holds them to one another (they name one window, one capacity input and one workload), selects
// each recorded event's runs (selection.SelectRecorded; a repository whose prepared selection facts
// the input lacks has its runs incomplete, named), runs the capacity run in memory once for each
// seed and scenario, each with a job model of its own, and prints a short summary of each: its
// runs, its jobs, the peak occupancy of each pool, and its verdict, incomplete with each reason
// where it is. With the request inputs it binds each trace to its collected job, writes the
// request-input sidecar before the runs, at target load checks the reader App's windows and writes
// the reader report where one is asked for, places each project job instance's traced requests on
// the run's clock, and prints each budget's API accounting (capacity.Account). It writes no stream
// file, and reads no network.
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
			"each reason a result is incomplete; it writes no stream file. With --traces and the request inputs given\n" +
			"with it, each trace is bound to the collected job its bindings file names, the request-input sidecar is\n" +
			"written before the runs, and each project job instance's traced requests are placed on the run's clock: at\n" +
			"the collected start plus each offset in recorded_schedule mode; otherwise an intrinsic request on the\n" +
			"instance's own clock and a state-driven one at the modeled wait or check post that makes it; none after a\n" +
			"cancelled instance's effective stop. Each budget's accounting follows: its counts, its busiest rolling hour\n" +
			"and reset windows against its primary limit, its content peaks, each missing contribution and its verdict\n" +
			"under the API budget's 80% criterion. Background callers play by their load relation at target load\n" +
			"(candidate under --multiplicity manifest) and as observed otherwise; a target-load run checks the reader\n" +
			"App's windows and, with --reader-report, writes the reader report before the runs.",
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
	return cmd
}

// capacityRunFlags is what `capacity run` was given.
type capacityRunFlags struct {
	window, capacityInput, manifest, sources, selectionInput, runnerPolicy, cancellationPolicy string
	mode, multiplicity, workload, seeds, scenarios                                             string
	requests                                                                                   capacityRequestFlags
}

// capacityRunInputs is what every run of one `capacity run` reads: the window, the capacity input,
// the arrival copies, the event sources, the selection document, the two policies, the competing
// coverage, the recorded play of recorded-schedule mode, and each fact the inputs lack.
type capacityRunInputs struct {
	mode         sim.CapacityMode
	w            window.Window
	in           capacity.Inputs
	arrivals     []sim.CapacityArrival
	sources      capacity.EventSources
	doc          selection.Document
	runner       capacity.RunnerPolicy
	cancellation capacity.CancellationPolicy
	coverage     []sim.CompetitorCoverage
	play         capacity.RecordedPlay
	multiplicity bool
	gaps         []string
	requests     *capacityRequests
}

func (f capacityRunFlags) run(stdout io.Writer) error {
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
	inputs, err := f.read(mode)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "mode: %s\nworkload: %s\nmultiplicity: %s, %d arrivals\nspan: %s to %s\nrules: %s, %s, %s\n", mode, f.workload, f.multiplicity,
		len(inputs.arrivals), inputs.w.From.UTC().Format(time.RFC3339), inputs.w.End().UTC().Format(time.RFC3339), capacityAdmission, capacityMerge, capacityPriority)
	if err := inputs.requests.printHeader(stdout, f.workload); err != nil {
		return err
	}
	for _, seed := range seeds {
		for _, scenario := range scenarios {
			report, err := inputs.runOnce(seed, scenario)
			if err != nil {
				return err
			}
			printCapacityRun(stdout, seed, scenario, report, inputs.gaps)
			if err := inputs.requests.printRun(stdout, report, inputs.gaps); err != nil {
				return err
			}
		}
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

// read reads each input strictly, holds them to one another, and prepares what every run reads.
func (f capacityRunFlags) read(mode sim.CapacityMode) (capacityRunInputs, error) {
	out := capacityRunInputs{mode: mode, multiplicity: f.multiplicity == multiplicityManifest}
	w, windowDigest, err := window.Read(f.window, "")
	if err != nil {
		return out, err
	}
	in, inputDigest, err := capacity.ReadInputs(f.capacityInput, "")
	if err != nil {
		return out, err
	}
	m, _, err := capacity.ReadManifest(f.manifest)
	if err != nil {
		return out, err
	}
	sources, _, err := capacity.ReadEventSources(f.sources)
	if err != nil {
		return out, err
	}
	filters, _, err := selection.ReadSelectionInput(f.selectionInput)
	if err != nil {
		return out, err
	}
	runner, _, err := capacity.ReadRunnerPolicy(f.runnerPolicy)
	if err != nil {
		return out, err
	}
	cancellation, _, err := capacity.ReadCancellationPolicy(f.cancellationPolicy)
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
	if err := sources.AccountsFor(w, windowDigest, in, inputDigest); err != nil {
		return out, err
	}
	doc, gaps, err := selectionDocument(in, filters, f.workload)
	if err != nil {
		return out, err
	}
	out.w, out.in, out.sources, out.doc, out.runner, out.cancellation = w, in, sources, doc, runner, cancellation
	out.arrivals = jobs.ArrivalsOf(m, out.multiplicity)
	run := requestRun{mode: string(mode), target: capacity.TargetLoad(string(mode), out.multiplicity), from: w.From, end: w.End(), cohortFrom: m.CohortFrom,
		cohortEnd: m.CohortEnd, arrivals: out.arrivals}
	if out.requests, err = f.requests.read(run, f.workload, in, cancellation); err != nil {
		return out, err
	}
	out.gaps = gaps
	for _, gap := range sources.Gaps() {
		out.gaps = append(out.gaps, "event sources: "+gap.Repository+" "+gap.Subject+": "+gap.Reason)
	}
	for _, gap := range runner.Incomplete {
		out.gaps = append(out.gaps, "runner policy: "+gap.Repository+" "+gap.Subject+": "+gap.Reason)
	}
	for _, gap := range cancellation.Incomplete {
		out.gaps = append(out.gaps, "cancellation policy: "+gap.Repository+" "+gap.Subject+": "+gap.Reason)
	}
	out.coverage = jobs.CoverageOf(runner)
	for _, src := range sources.Sources {
		if src.SourceKind == nil || *src.SourceKind != capacity.SourceSchedule {
			continue
		}
		// A schedule's record is the capacity input's runs, read over the input's reach, where the
		// source holds every event of the class; else its record covers no part of the span.
		coverage := sim.CompetitorCoverage{Competitor: src.SourceID, Kind: sim.CompetitorSchedule}
		if src.CoverageComplete {
			coverage.From, coverage.End = in.From, in.End
		}
		out.coverage = append(out.coverage, coverage)
	}
	if mode == sim.ModeRecordedSchedule {
		if out.play, err = capacity.RecordedSchedule(in, doc, w.From, w.End()); err != nil {
			return out, err
		}
	}
	return out, nil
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
// templates, outcome fits, pools and bound event sources of the inputs.
func (c capacityRunInputs) runOnce(seed uint64, scenario sim.CopyScenario) (*sim.CapacityReport, error) {
	opts := sim.Options{Admission: capacityAdmission, Merge: capacityMerge, Priority: capacityPriority, Seed: seed,
		Capacity: &sim.CapacityOptions{Mode: c.mode, Arrivals: c.arrivals, Scenario: scenario, ReEntry: sim.FitReEntry(c.w), Coverage: c.coverage}}
	var extra []string
	if c.mode == sim.ModeRecordedSchedule {
		opts.Capacity.Jobs = jobs.NewRecorded(c.play)
	} else {
		templates, gaps, err := capacity.JobTemplates(c.in)
		if err != nil {
			return nil, err
		}
		pools, poolGaps := jobs.PoolsOf(c.runner, c.in)
		bound, err := jobs.Binding{Mode: c.mode, Inputs: c.in, Sources: c.sources, Document: c.doc, Arrivals: c.arrivals, Pools: pools,
			From: c.w.From, End: c.w.End(), Multiplicity: c.multiplicity}.Bind()
		if err != nil {
			return nil, err
		}
		cancellation := c.cancellation
		model, err := jobs.New(jobs.Config{Mode: c.mode, Pools: bound.Pools, Runs: bound.Runs, Merged: bound.Merged,
			Durations: jobs.RecordedDurations(templates), Outcomes: jobs.NewFittedOutcomes(capacity.OutcomeCounts(c.in, c.cancellation)),
			Triggered: bound.Triggered, Cancellation: &cancellation})
		if err != nil {
			return nil, err
		}
		conflicts := sim.FitConflicts(sim.WindowStretches(c.w))
		opts.Capacity.Jobs, opts.Capacity.Conflicts = model, &conflicts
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
		return nil, err
	}
	got.Capacity.Incomplete = append(got.Capacity.Incomplete, extra...)
	return got.Capacity, nil
}

// printCapacityRun writes one run's summary: its seed and scenario, the runs and job instances it
// started (the competing repositories' recorded jobs apart), the peak occupancy of each pool, and
// its verdict, complete, or incomplete with the count of its reasons and each of the first of
// them, the inputs' own gaps first.
func printCapacityRun(stdout io.Writer, seed uint64, scenario sim.CopyScenario, report *sim.CapacityReport, gaps []string) {
	runs, started, competing := 0, 0, 0
	running, peak := map[string]int{}, map[string]int{}
	for _, ev := range report.Events {
		switch {
		case ev.Kind == sim.EventWorkflowCreated:
			runs++
		case ev.Kind == sim.EventJobStarted && ev.Job != nil:
			if ev.Job.Attempt == "" {
				competing++
			} else {
				started++
			}
			pool := cmp.Or(ev.Job.Pool, "recorded runners")
			running[pool]++
			peak[pool] = max(peak[pool], running[pool])
		case ev.Kind == sim.EventJobEnded && ev.Job != nil && ev.Job.SlotReleased:
			running[cmp.Or(ev.Job.Pool, "recorded runners")]--
		}
	}
	fmt.Fprintf(stdout, "run: seed %d, scenario %s\n  runs: %d\n  jobs: %d started, %d competing recorded jobs\n", seed, scenario, runs, started, competing)
	for _, pool := range slices.Sorted(maps.Keys(peak)) {
		fmt.Fprintf(stdout, "  peak occupancy: %s %d\n", pool, peak[pool])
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
