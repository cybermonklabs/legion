package main

import (
	"io"

	"github.com/spf13/cobra"
)

// harnessCommands are the constructors of `legion harness`'s commands, in the order they were
// registered.
var harnessCommands []func(stdout, stderr io.Writer) *cobra.Command

// registerHarnessCommand adds a command under `legion harness`. A file of this package that
// declares one calls it from its own init function, so adding a command edits no other file.
// stderr is the URL rule's writer (redact.Writer), as every command's own is.
func registerHarnessCommand(newCommand func(stdout, stderr io.Writer) *cobra.Command) {
	harnessCommands = append(harnessCommands, newCommand)
}

// newHarnessCommand is `legion harness`, the agent harness: sessions that are ordered event logs
// in a Postgres database of their own, served to clients over ACP.
func newHarnessCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := group(&cobra.Command{Use: "harness", Short: "run the agent harness: sessions kept as event logs in Postgres, served over ACP"})
	for _, newCommand := range harnessCommands {
		cmd.AddCommand(newCommand(stdout, stderr))
	}
	return cmd
}
