package main

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/spf13/cobra"
)

func addRoleView(program *clikit.Program, parent *cobra.Command) {
	cmd := &cobra.Command{Use: "view ROLE", Short: "Show the live holder of an Envoy role.", RunE: runRoleView}
	clikit.AddOutputFlags(cmd)

	parent.AddCommand(cmd)
	program.Declare(cmd, clikit.Declaration{
		Kind: clikit.Resource, Source: "local", Right: clikit.NoRight,
		Description: "Read a role from the listener. This does not claim or release a role. Use role claim to take a role for the calling session.",
		Input:       "None. The command does not read stdin.",
		Output:      "The live holder in text by default, or the listener’s holder object with --json.",
		Fields:      []string{"capabilities", "claim_revision", "claimed_at", "client_instance_id", "dir", "handed_back", "holder", "holder_epoch", "holder_state", "last_seen", "machine_id", "role", "title", "/capabilities/-"},
		Errors:      "The role has no live holder or the listener lookup failed. In an agent session whose identity cannot be read, with no socket and no bearer, it exits 1 (UNKNOWN_IDENTITY) and reads nothing.",
		Authority:   "Uses the configured listener bearer or broker credential. Managed calls use their owner session and cannot fall back to another session.",
		Examples:    []clikit.Example{{Command: "envoy role view example-lead", Class: "fake"}},
		Arguments:   []clikit.Argument{{Name: "ROLE", Binding: "role", Required: true, Selector: "", Description: "ROLE identifies the item."}},
	})
}
