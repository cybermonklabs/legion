package main

import (
	"fmt"
	"maps"
	"slices"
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
	in.Filter.Local, _ = cmd.Flags().GetBool("local")
	if dryRun, _ := cmd.Flags().GetBool("dry-run"); dryRun {
		preview, err := ops.PreviewBroadcast(cmd.Context(), in)
		if err != nil {
			return opsFailure(err)
		}
		return emitValue(cmd, clikit.Composite, preview, previewText(preview))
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

// previewText is the dry run's text. A preview that read the listener (spec R15's yes) lists each
// session and the count. One that read nothing lists the filters the send gives the listener, one
// "  key: value" line each, and with a socket says that the send also leaves out the session the
// socket names, which the filters cannot name.
func previewText(preview envoyops.BroadcastPreview) string {
	if list := preview.Sessions; list != nil {
		return sessionLines(list.Items) + fmt.Sprintf("Would send to %d sessions.\n", len(list.Items))
	}
	var text strings.Builder
	text.WriteString("This preview made no connection, so it lists no sessions. The send reads the sessions that match these filters:\n")
	values := preview.Query.Values()
	if len(values) == 0 {
		text.WriteString("  none: every session the listener lists\n")
	}
	for _, key := range slices.Sorted(maps.Keys(values)) {
		fmt.Fprintf(&text, "  %s: %s\n", key, values.Get(key))
	}
	if preview.SocketSessionExcluded {
		text.WriteString("The send also leaves out this session, which the agent socket names when the send runs.\n")
	}
	return text.String()
}
