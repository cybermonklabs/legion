package main

import (
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"

	"github.com/sjawhar/legion/daemon/internal/app/clicmd"
	"github.com/sjawhar/legion/daemon/internal/clikit"
	"github.com/spf13/cobra"
)

// forwarded is each command legion runs by executing legiond, by its words, with the help line
// legion lists for it.
var forwarded = []struct {
	words []string
	short string
}{
	{[]string{"start"}, "run the Legion daemon from legion.yaml in the foreground"},
	{[]string{"config", "check"}, "check legion.yaml as `legion start` reads it, running none of its key commands, and exit without starting"},
	{[]string{"controller", "start"}, clicmd.ControllerStartShort},
	{[]string{"probe-boot"}, clicmd.ProbeBootShort},
	{[]string{"merge-history-report"}, clicmd.MergeHistoryReportShort},
}

// forwardAtStartup names the daemon commands that can exec before installing signal handlers.
func forwardAtStartup(args []string) string {
	for _, forward := range forwarded {
		if len(args) < len(forward.words) || !slices.Equal(args[:len(forward.words)], forward.words) {
			continue
		}
		if _, moved := movedForm(args); moved {
			return ""
		}
		return strings.Join(forward.words, " ")
	}
	return ""
}

func addDaemonForwards(root *cobra.Command) {
	for _, forward := range forwarded {
		parent := root
		for _, word := range forward.words[:len(forward.words)-1] {
			for _, child := range parent.Commands() {
				if child.Name() == word {
					parent = child
					break
				}
			}
		}
		cmd := &cobra.Command{Use: forward.words[len(forward.words)-1], Short: forward.short, DisableFlagParsing: true}
		cmd.RunE = func(cmd *cobra.Command, _ []string) error {
			signal.Reset(os.Interrupt, syscall.SIGTERM)
			if status, ok := signalled(cmd.Context()); ok {
				return clicmd.ExitCode(status)
			}
			if err := cmd.Context().Err(); err != nil {
				return err
			}
			return clikit.ExecSibling("legiond", os.Args[1:]...)
		}
		parent.AddCommand(cmd)
	}
}
