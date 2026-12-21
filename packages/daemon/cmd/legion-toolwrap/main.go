// Command legion-toolwrap supervises one tool process of a harness executor (package toolwrap).
// An executor starts it for every tool call, so it is a program of its own, small and quick to
// start, rather than a command of `legion`.
package main

import (
	"os"

	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
)

func main() {
	os.Exit(toolwrap.Main(os.Stdin, os.Stdout))
}
