//go:build !linux

package main

import (
	"context"
	"fmt"
	"io"
)

// watchGitRefusals leaves git as it is: only a Linux pod has a worker shim's log.
func watchGitRefusals(env []string) []string { return env }

func runGitRefusals(_ context.Context, args []string, _, stderr io.Writer) int {
	fmt.Fprintln(stderr, gitRefusalsUsage)
	if len(args) == 1 && helpRequested(args[0]) {
		return 0
	}
	return 2
}
