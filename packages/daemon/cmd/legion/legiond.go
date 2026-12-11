package main

import (
	"os"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/clikit"
	"github.com/spf13/cobra"
)

var forwarded = []string{"start", "config check"}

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
		cmd.RunE = func(_ *cobra.Command, _ []string) error { return clikit.ExecSibling("legiond", os.Args[1:]...) }
		parent.AddCommand(cmd)
	}
}
