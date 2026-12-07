package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/sim/capacity"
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
			// proof reads are among the input's sources.
			prepared := map[string]*selection.Facts{}
			readAt := time.Now().UTC().Truncate(time.Second)
			for repo, dir := range gitDirs {
				r := facts.Repositories[repo]
				if r == nil || r.Coverage == nil || r.Coverage.OccupancyOnly {
					continue
				}
				f := selection.PrepareFacts(repo, r, collect.NewSelectionGit(cmd.Context(), dir), input, r.Coverage.CandidateRevision, readAt)
				prepared[repo] = &f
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
		newSelectionInputCommand(stdout), newSelectCommand(stdout), newPoliciesCommand(stdout), newSourcesCommand(stdout))
}

// newPoliciesCommand is `legion-sim capacity policies --capacity-input <file> --workload
// <historical|sha> [--background <file>] [--commit <sha>] --runner-out <file> --cancellation-out
// <file>`: it writes the runner policy and the cancellation policy of the workload from a capacity
// input (capacity.BuildRunnerPolicy, capacity.BuildCancellationPolicy), each in canonical JSON, and
// prints each file's SHA-256, the run header's runner_policy_digest and cancellation_policy_digest.
// It reads no network, and writes neither file where either policy cannot be written.
func newPoliciesCommand(stdout io.Writer) *cobra.Command {
	var capacityInput, workload, background, commit, runnerOut, cancellationOut string
	cmd := &cobra.Command{
		Use:   "policies",
		Short: "write the runner policy and the cancellation policy of a workload from a capacity input, without network reads",
		Long: "Write the runner policy of a workload (each pool with its capacity, its repositories, the runner labels of\n" +
			"the recorded jobs it takes and the competing occupancy it includes) and its cancellation policy (each\n" +
			"cancelling act at each workload revision, with its trigger, actor, request time, the request-to-stop\n" +
			"delays the record's direct evidence gives, and its calls). A fact the capacity input lacks is named,\n" +
			"and the policy is then incomplete: never a pool with no limit, and never a delay the record does not join.",
		Args: noArguments,
		RunE: func(*cobra.Command, []string) error {
			for _, field := range []struct{ flag, value string }{{"--capacity-input", capacityInput}, {"--workload", workload},
				{"--runner-out", runnerOut}, {"--cancellation-out", cancellationOut}} {
				if field.value == "" {
					return usageError{fmt.Errorf("%s is required", field.flag)}
				}
			}
			in, inputDigest, err := capacity.ReadInputs(capacityInput, "")
			if err != nil {
				return err
			}
			var backgroundDigest *string
			if background != "" {
				data, err := os.ReadFile(background)
				if err != nil {
					return err
				}
				if !json.Valid(data) {
					return fmt.Errorf("background manifest %s is no JSON value", background)
				}
				sum := sha256.Sum256(data)
				digest := hex.EncodeToString(sum[:])
				backgroundDigest = &digest
			}
			producer := commitOf(commit)
			runner, err := capacity.BuildRunnerPolicy(in, inputDigest, backgroundDigest, workload, producer)
			if err != nil {
				return err
			}
			cancellation, err := capacity.BuildCancellationPolicy(in, inputDigest, backgroundDigest, workload, producer)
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
	cmd.Flags().StringVar(&background, "background", "", "the background manifest, whose digest each policy names (optional)")
	cmd.Flags().StringVar(&commit, "commit", "", "the commit of the simulator, read from the build where it is not given")
	cmd.Flags().StringVar(&runnerOut, "runner-out", "", "the runner policy to write atomically")
	cmd.Flags().StringVar(&cancellationOut, "cancellation-out", "", "the cancellation policy to write atomically")
	return cmd
}

// newSourcesCommand is `legion-sim capacity sources --window <file> --capacity-input <file> --manifest
// <file> [--commit <sha>] --out <file>`: it writes API contract v9's event-source manifest of a
// replay span (capacity.BuildEventSources) from the window, the capacity input built from it and the
// arrival manifest drawn over it, each read strictly, in canonical JSON, and prints the file's
// SHA-256, the run header's event_source_manifest_digest, its status and each fact it lacks. It
// reads no network.
func newSourcesCommand(stdout io.Writer) *cobra.Command {
	var windowPath, capacityInput, manifest, commit, out string
	cmd := &cobra.Command{
		Use:   "sources",
		Short: "write the event-source manifest of a window's recorded events under an arrival manifest, without network reads",
		Long: "Write API contract v9's event-source manifest of a window: each recorded (workflow, event) class of the\n" +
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
