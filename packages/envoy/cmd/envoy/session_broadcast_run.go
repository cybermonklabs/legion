package main

import (
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/envoyops"
	"github.com/spf13/cobra"
)

func runSessionBroadcast(cmd *cobra.Command, _ []string) error {
	invocation, err := invocationID(cmd)
	if err != nil {
		return err
	}
	ops, err := newOps(cmd)
	if err != nil {
		return err
	}
	in := envoyops.BroadcastInput{Filter: sessionFilter(cmd), InvocationID: invocation}
	in.AllMachines, _ = cmd.Flags().GetBool("all-machines")
	if dryRun, _ := cmd.Flags().GetBool("dry-run"); dryRun {
		list, err := ops.PreviewBroadcast(cmd.Context(), in)
		if err != nil {
			return opsFailure(err)
		}
		return emitValue(cmd, clikit.Composite, list, sessionLines(list.Items)+fmt.Sprintf("Would send to %d sessions; the first page counted %d.\n", len(list.Items), list.Total))
	}
	if in.Message.Text, err = messageText(cmd, ops); err != nil {
		return err
	}
	result, err := ops.Broadcast(cmd.Context(), in)
	if err != nil {
		return opsFailure(err)
	}
	var text strings.Builder
	for _, step := range result.Sent {
		fmt.Fprintf(&text, "Sent to %s (key %s)\n", step.Session, step.Key)
	}
	fmt.Fprintf(&text, "Invocation ID: %s\n", result.InvocationID)
	return emitValue(cmd, clikit.Composite, result, text.String())
}
