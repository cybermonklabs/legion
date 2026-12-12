package main

import (
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/sjawhar/legion/daemon/internal/app/clicmd"
	"github.com/sjawhar/legion/daemon/internal/clikit"
	"github.com/spf13/cobra"
)

var forwarded = []string{"start", "config check", "controller start", "probe-boot", "merge-history-report"}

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
	case "controller":
		if len(args) > 1 && args[1] == "start" {
			return "controller start"
		}
	case "probe-boot", "merge-history-report":
		return args[0]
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
		switch route {
		case "config check":
			short = "check legion.yaml as `legion start` reads it, running none of its key commands, and exit without starting"
		case "controller start":
			short = "start the operator's controller from controller.yaml"
		case "probe-boot":
			short = "run the boot probe: build the daemon, start it and check its health"
		case "merge-history-report":
			short = "read the merge history of this project's repositories from GitHub and report it"
		}
		cmd := &cobra.Command{Use: words[len(words)-1], Short: short, DisableFlagParsing: true}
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
