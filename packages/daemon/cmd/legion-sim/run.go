package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// newRunCommand is `legion-sim run --window <file> --admission <rule> --merge <rule> --priority
// <rule> --seed <n> [--json]`: it reads one window file, runs it under one rule of each kind
// picked by name, and prints what became of each of its issues. The measures of the spec's R4,
// and a run over many seeds, come with the step that builds them.
func newRunCommand(stdout io.Writer, rules *sim.Registry) *cobra.Command {
	var windowPath, sha256, admission, merge, priority string
	var seed uint64
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "run",
		Short: "run one recorded window under one admission, merge and priority rule",
		Long: "Run one recorded window file under one rule of each kind, picked by name\n" +
			"(`legion-sim rules` lists them), and print what became of each of its issues.\n" +
			"A rule's name may carry its parameters, as main+cap=150+p0bound=20.",
		Args: noArguments,
		RunE: func(*cobra.Command, []string) error {
			if windowPath == "" {
				return usageError{errors.New("--window is required")}
			}
			w, _, err := window.Read(windowPath, sha256)
			if err != nil {
				return err
			}
			result, err := sim.Run(w, sim.Options{
				Rules: rules, Admission: admission, Merge: merge, Priority: priority, Seed: seed,
			})
			if err != nil {
				return usageError{err}
			}
			if asJSON {
				encoder := json.NewEncoder(stdout)
				encoder.SetIndent("", "  ")
				return encoder.Encode(result)
			}
			printRun(stdout, result)
			return nil
		},
	}
	cmd.Flags().StringVar(&windowPath, "window", "", "path to the window input file to run")
	cmd.Flags().StringVar(&sha256, "sha256", "", "the sha256 the window file must have, checked before it is read")
	cmd.Flags().StringVar(&admission, "admission", "main", "the admission rule to run under, with its parameters")
	cmd.Flags().StringVar(&merge, "merge", "recorded", "the merge rule to run under, with its parameters")
	cmd.Flags().StringVar(&priority, "priority", "priority-first", "the priority rule to run under, with its parameters")
	cmd.Flags().Uint64Var(&seed, "seed", 1, "the seed every draw of the run reads")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the run's result as JSON")
	return cmd
}

// printRun writes a run's result as text: the rule of each kind it took and its seed, then one
// line for each issue of the window with its first start, each of the cap's slots it took and
// gave back, and when it was done, then the count of each kind of conflict decision and the
// signals the window holds no reading of.
func printRun(stdout io.Writer, result sim.Result) {
	for _, kind := range sim.Kinds {
		fmt.Fprintf(stdout, "%s: %s\n", kind, result.Rules[kind])
	}
	fmt.Fprintf(stdout, "seed: %d\n", result.Seed)
	fmt.Fprintf(stdout, "issues: %d\n", len(result.Issues))
	for _, key := range slices.Sorted(maps.Keys(result.Issues)) {
		issue := result.Issues[key]
		slots := make([]string, len(issue.Slots))
		for i, slot := range issue.Slots {
			slots[i] = moment(slot.Taken) + "-" + moment(slot.Given)
		}
		fmt.Fprintf(stdout, "  %s: started %s, slots [%s], done %s\n",
			key, moment(issue.FirstStart), strings.Join(slots, " "), moment(issue.Done))
	}
	for _, source := range sim.ConflictSources {
		fmt.Fprintf(stdout, "conflicts %s: %d\n", source, result.Conflicts.Counts[source])
	}
	if len(result.UnrecordedSignals) > 0 {
		fmt.Fprintf(stdout, "signals with no reading: %s\n", strings.Join(result.UnrecordedSignals, ", "))
	}
}

// moment is a moment of a run as the text output writes it, and "none" for one the run never
// reached.
func moment(at time.Time) string {
	if at.IsZero() {
		return "none"
	}
	return at.UTC().Format(time.RFC3339)
}
