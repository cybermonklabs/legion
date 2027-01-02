package main

import (
	"fmt"

	"github.com/sjawhar/envoy/clikit"
	"github.com/spf13/cobra"
)

func runRoleView(cmd *cobra.Command, args []string) error {
	ops, err := newOps(cmd)
	if err != nil {
		return err
	}
	lookup, err := ops.ViewRole(cmd.Context(), args[0])
	if err != nil {
		return opsFailure(err)
	}
	holder := lookup.Holder
	return emit(cmd, clikit.Resource, lookup.Raw, fmt.Sprintf("%s is held by %s (%s) on %s\n", holder.Role, holder.Holder, holder.HolderState, holder.MachineID))
}
