package main

import (
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// newExpectCommand is `legion-sim expect <file>...`: it runs each hand-written fixture window
// under every rule and seed the window's own file names, twice with the same seed and once
// with another, and prints one line for each measure of the spec's R4 whose value differs from
// the one the window's author worked out by hand. It is the check k1 of the issue's
// verification, which the fixture windows of internal/sim/testdata/windows are read by.
func newExpectCommand(stdout io.Writer, rules *sim.Registry) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "expect <file>...",
		Short: "check each hand-written window against the values its author worked out by hand",
		Long: "Run each window file given under every rule and seed the file names, twice with the\n" +
			"same seed and once with another, and read its scorecard from its own record with no\n" +
			"run. Print one line for each window, rule and measure whose value differs from the\n" +
			"one the file gives, for two runs of one seed that differ, and for an output that does\n" +
			"not name its rules, its seed, its assumptions, its scenario or the count of each kind\n" +
			"of conflict decision. A window whose every hand-worked value stands prints one line\n" +
			"saying so; any difference exits 1.",
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) == 0 {
				return usageError{errors.New("expect takes the window files to check")}
			}
			return nil
		},
		RunE: func(_ *cobra.Command, args []string) error {
			differed := false
			for _, path := range args {
				w, _, err := window.Read(path, "")
				if err != nil {
					return err
				}
				lines := sim.CheckExpected(windowName(path), w, rules)
				for _, line := range lines {
					fmt.Fprintln(stdout, line)
				}
				if len(lines) > 0 {
					differed = true
					continue
				}
				fmt.Fprintf(stdout, "%s: every hand-worked value stands\n", windowName(path))
			}
			if differed {
				return exitCode(1)
			}
			return nil
		},
	}
	return cmd
}

// windowName is what the check calls the window at path: the name of its file without the
// extension.
func windowName(path string) string {
	return strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
}
