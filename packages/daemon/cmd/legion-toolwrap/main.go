// Command legion-toolwrap supervises one tool process of a harness executor (package toolwrap).
// An executor starts it for every tool call, so it is a program of its own, small and quick to
// start, rather than a command of `legion`.
package main

import (
	"fmt"
	"os"

	"github.com/sjawhar/legion/daemon/internal/agentsession/filetool"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
)

func main() {
	if len(os.Args) > 1 {
		mode, args := os.Args[1], os.Args[2:]
		unprivileged := len(args) > 0 && args[0] == toolwrap.FlagUnprivileged
		if unprivileged {
			args = args[1:]
		}
		switch {
		case mode == toolwrap.ModeExec:
			os.Exit(toolwrap.ExecHeld(unprivileged, args))
		case mode == toolwrap.ModeFile && len(args) == 1:
			if err := toolwrap.Gate(); err != nil {
				os.Exit(125)
			}
			if unprivileged {
				if err := toolwrap.RequireNoCapabilities(); err != nil {
					fmt.Fprintln(os.Stderr, "toolwrap:", err)
					os.Exit(126)
				}
			}
			os.Exit(filetool.Main(args[0], os.Stdin, os.Stdout))
		}
	}
	os.Exit(toolwrap.Main(os.Stdin, os.Stdout))
}
