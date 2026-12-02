package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"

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
	fmt.Fprintf(stdout, "from: %s\nto: %s\n", moment(card.From), moment(card.To))
	for _, measured := range sim.MeasuresOf(card) {
		fmt.Fprintf(stdout, "%s: %s\n", measured.Name, number(measured.Value))
	}
}

// number is a measure's value as the text output writes it: its shortest form that reads back
// as the same number.
func number(value float64) string {
	return strconv.FormatFloat(value, 'g', -1, 64)
}
