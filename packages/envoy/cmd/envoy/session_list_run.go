package main

import (
	"fmt"

	"github.com/sjawhar/envoy/clikit"
	"github.com/spf13/cobra"
)

func runSessionList(cmd *cobra.Command, _ []string) error {
	ops, err := newOps(cmd)
	if err != nil {
		return err
	}
	filter := sessionFilter(cmd)
	if all, _ := cmd.Flags().GetBool("all"); all {
		list, err := ops.ListAllSessions(cmd.Context(), filter)
		if err != nil {
			return opsFailure(err)
		}
		return emitValue(cmd, clikit.List, list, sessionLines(list.Items)+fmt.Sprintf("%d sessions; the first page counted %d.\n", len(list.Items), list.Total))
	}
	limit, _ := cmd.Flags().GetInt("limit")
	page, err := ops.ListSessions(cmd.Context(), filter, limit)
	if err != nil {
		return opsFailure(err)
	}
	return emit(cmd, clikit.List, page.Raw, sessionLines(page.Value))
}
