// Command legion-toolwrap supervises one tool process of a harness executor (package toolwrap).
// An executor starts it for every tool call, so it is a program of its own, small and quick to
// start, rather than a command of `legion`.
// To keep startup small, its harness dependencies are toolwrap, filetool and toolargs.
package main

import (
	"os"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/filetool"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/toolwrap"
)

func main() {
	if code, ok := toolwrap.RunHeld(os.Args[1:], filetool.Main); ok {
		os.Exit(code)
	}
	os.Exit(toolwrap.Main(os.Stdin, os.Stdout))
}
