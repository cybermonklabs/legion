package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// newScoreCommand is `legion-sim score --window <file> [--sha256 <sum>] [--json]`: it reads the
// measures of the spec's R4 from a window's own record, with no simulation. It takes no rule,
// no seed and no scenario: a window's own scorecard needs no forecast.
func newScoreCommand(stdout io.Writer) *cobra.Command {
	var windowPath, sha256 string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "score",
		Short: "read the measures of a recorded window from its record, with no simulation",
		Long: "Read one window file and print the measures of the record it holds: the issues done,\n" +
			"the work that waits for a slot, the slots, the send-back loops, the waits, the wait of\n" +
			"urgent work and the merge queues. It runs no simulation and takes no rule or seed.",
		Args: noArguments,
		RunE: func(*cobra.Command, []string) error {
			if windowPath == "" {
				return usageError{errors.New("--window is required")}
			}
			w, _, err := window.Read(windowPath, sha256)
			if err != nil {
				return err
			}
			card := sim.Score(w)
			if asJSON {
				encoder := json.NewEncoder(stdout)
				encoder.SetIndent("", "  ")
				return encoder.Encode(card)
			}
			printScorecard(stdout, card)
			return nil
		},
	}
	cmd.Flags().StringVar(&windowPath, "window", "", "path to the window input file to score")
	cmd.Flags().StringVar(&sha256, "sha256", "", "the sha256 the window file must have, checked before it is read")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the scorecard as JSON")
	return cmd
}

// printScorecard writes a scorecard as text: where it was read from, the span it is over, and
// each measure on a line of its own, the window's first day under firstDay.
func printScorecard(stdout io.Writer, card sim.Scorecard) {
	fmt.Fprintf(stdout, "source: %s\n", card.Source)
	fmt.Fprintf(stdout, "from: %s\nto: %s\n", sim.Moment(card.From), sim.Moment(card.To))
	printDemandDiagnostic(stdout, card.Source, card.DemandDiagnostics())
	for _, measured := range sim.MeasuresOf(card) {
		fmt.Fprintf(stdout, "%s: %s\n", measured.Name, sim.Number(measured.Value))
	}
}

// printDemandDiagnostic labels assumption exposure separately from the measures of R4.
func printDemandDiagnostic(stdout io.Writer, source string, diagnostic sim.DemandDiagnostic) {
	fmt.Fprintf(stdout, "R3 %s unknown-binding issue-hours: %s\n", source, sim.Number(diagnostic.UnknownBindingIssueHours))
	if diagnostic.FirstDay != nil {
		fmt.Fprintf(stdout, "R3 %s first-day unknown-binding issue-hours: %s\n",
			source, sim.Number(diagnostic.FirstDay.UnknownBindingIssueHours))
	}
	if diagnostic.Warning != "" {
		fmt.Fprintf(stdout, "R3 warning: %s\n", diagnostic.Warning)
	}
}
