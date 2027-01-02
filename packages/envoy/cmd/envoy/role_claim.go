package main

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/spf13/cobra"
)

func addRoleClaim(program *clikit.Program, parent *cobra.Command) {
	cmd := &cobra.Command{Use: "claim ROLE", Short: "Take an Envoy role for the calling session.", RunE: runRoleClaim}
	clikit.AddOutputFlags(cmd)

	parent.AddCommand(cmd)
	program.Declare(cmd, clikit.Declaration{
		Kind: clikit.Composite, Source: "local", Right: clikit.NoRight,
		Description:  "Take ROLE, even if another session holds it. A successful change releases this session’s previous role. A failed change keeps it. Use role view to check a holder without changing the role.",
		Input:        "None. The command does not read stdin.",
		Output:       "The role taken, the previous role when released, and any warnings.",
		Fields:       []string{"role", "released", "warnings", "/warnings/-"},
		OutputSchema: outputSchema("role-claim"),
		Errors:       "Without a socket, it exits 1 (NO_SOCKET) and sends nothing. The local program refused the request or could not answer: no_session, not_connected, turn_over or SESSION_CHANGED. The current role can be fixed (role_fixed) or the claim refused (refused).",
		Authority:    "Requires the calling session’s local Envoy socket, which acts for its owning session. Without a socket, nothing goes to the listener.",
		Examples:     []clikit.Example{{Command: "envoy role claim example-lead", Class: "fake"}},
		Arguments:    []clikit.Argument{{Name: "ROLE", Binding: "role", Required: true, Selector: "", Description: "ROLE identifies the item."}},
		Marks:        clikit.Marks{Writes: true, Idempotent: false},
		ExitCodes:    []clikit.Exit{{Code: outcomeUnknown, Meaning: "The request reached the socket and its answer was lost. The command does not replay it."}},
	})
}
