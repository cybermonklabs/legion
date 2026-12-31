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
		Kind: clikit.Composite, Source: "local",
		Description: "Take ROLE, even if another session holds it. A successful change releases this session’s previous role. A failed change keeps it. Use role view to check a holder without changing the role.",
		Input:       "None. The command does not read stdin.",
		Output:      "The role taken, the previous role when released, and any warnings.",
		Fields:      []string{"role", "released", "warnings", "session_id", "machine_id", "dir", "title", "topics", "holder_epoch"},
		Errors:      "The local program or listener refused the request or could not answer. Errors include no_session, not_connected, turn_over, and SESSION_CHANGED. The current role can be fixed (role_fixed) or the claim refused (refused).",
		Authority:   "The local socket acts for its owning session. Without a socket, the listener requires a detected session and its credential under the usual listener rules.",
		Examples:    []clikit.Example{{Command: "envoy role claim example-lead", Class: "fake"}},
		Arguments:   []clikit.Argument{{Name: "ROLE", Binding: "role", Required: true, Selector: "", Description: "ROLE identifies the item."}},
		Marks:       clikit.Marks{Writes: true, Idempotent: false},
		ExitCodes:   []clikit.Exit{{Code: outcomeUnknown, Meaning: "The request reached the socket and its answer was lost. The command does not replay it."}},
	})
}
