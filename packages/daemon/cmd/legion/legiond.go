package main

import (
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/sjawhar/legion/daemon/internal/clikit"
	"github.com/spf13/cobra"
)

var forwarded = []string{"start", "config check"}

// forwardAtStartup names the daemon commands that can exec before installing signal handlers.
func forwardAtStartup(args []string) string {
	if len(args) == 0 {
		return ""
	}
	switch args[0] {
	case "start":
		if _, moved := movedForm(args); !moved {
			return "start"
		}
	case "config":
		if len(args) > 1 && args[1] == "check" {
			return "config check"
		}
	}
	return ""
}

func addDaemonForwards(root *cobra.Command) {
	for _, route := range forwarded {
		words := strings.Fields(route)
		parent := root
		for _, word := range words[:len(words)-1] {
			for _, child := range parent.Commands() {
				if child.Name() == word {
					parent = child
					break
				}
			}
		}
		short := "run the Legion daemon from legion.yaml in the foreground"
		if route == "config check" {
			short = "check legion.yaml as `legion start` reads it, running none of its key commands, and exit without starting"
		}
		cmd := &cobra.Command{Use: words[len(words)-1], Short: short, DisableFlagParsing: true}
		cmd.RunE = func(cmd *cobra.Command, _ []string) error {
			signal.Reset(os.Interrupt, syscall.SIGTERM)
			if status, ok := signalled(cmd.Context()); ok {
				return exitCode(status)
			}
			if err := cmd.Context().Err(); err != nil {
				return err
			}
			return clikit.ExecSibling("legiond", os.Args[1:]...)
		}
		parent.AddCommand(cmd)
	}
}
