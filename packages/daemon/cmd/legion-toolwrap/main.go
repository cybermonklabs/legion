// Command legion-toolwrap supervises one tool process of a harness executor (package toolwrap).
// An executor starts it for every tool call, so it is a program of its own, small and quick to
// start, rather than a command of `legion`.
// To keep startup small, its harness dependencies are toolwrap, filetool and toolargs.
package main

import (
	"fmt"
	"os"

	"github.com/sjawhar/legion/daemon/internal/agentsession/filetool"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
)

func main() {
	probe := (len(os.Args) == 3 || len(os.Args) == 4) && os.Args[1] == toolwrap.ModeProbeNamespace
	if probe || len(os.Args) == 2 && os.Args[1] == toolwrap.ModeNamespace {
		if err := toolwrap.PrepareNamespace(); err != nil {
			fmt.Fprintln(os.Stderr, "toolwrap:", err)
			os.Exit(2)
		}
		if probe {
			// A fourth argument names the tool user the namespace maps, whom the probe runs as.
			var tool *toolwrap.Identity
			if len(os.Args) == 4 {
				var err error
				if tool, err = toolwrap.ParseIdentityFlag(os.Args[3]); err != nil {
					fmt.Fprintln(os.Stderr, "toolwrap:", err)
					os.Exit(2)
				}
			}
			fmt.Fprintln(os.Stderr, "toolwrap: checking that a detached tool can run and is visible")
			if err := toolwrap.ProbeNamespaceTool(os.Args[2], tool); err != nil {
				fmt.Fprintln(os.Stderr, "toolwrap:", err)
				os.Exit(2)
			}
			return
		}
	}
	if code, ok := toolwrap.RunHeld(os.Args[1:], filetool.Main); ok {
		os.Exit(code)
	}
	os.Exit(toolwrap.Main(os.Stdin, os.Stdout))
}
