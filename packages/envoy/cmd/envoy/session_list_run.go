package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/spf13/cobra"
)

func runSessionList(cmd *cobra.Command, _ []string) error {
	ops, err := newOps(cmd)
	if err != nil {
		return err
	}
	filter := sessionFilter(cmd)
	filter.Local, _ = cmd.Flags().GetBool("local")
	filter.Untitled = true
	filter.IncludeUnresponsive = true
	if all, _ := cmd.Flags().GetBool("all"); all {
		list, err := ops.ListAllSessions(cmd.Context(), filter)
		if err != nil {
			return opsFailure(err)
		}
		return emitValue(cmd, clikit.List, list, sessionListLines(list.Items)+fmt.Sprintf("%d sessions\n", len(list.Items)))
	}
	limit, _ := cmd.Flags().GetInt("limit")
	page, err := ops.ListSessions(cmd.Context(), filter, limit)
	if err != nil {
		return opsFailure(err)
	}
	return emit(cmd, clikit.List, page.Raw, sessionListLines(page.Value))
}

func sessionListLines(items []listenerwire.SessionInfo) string {
	var text strings.Builder
	for _, item := range items {
		line := strings.TrimSuffix(sessionLines([]listenerwire.SessionInfo{item}), "\n")
		fmt.Fprintf(&text, "%s\t%s\n", line, textTime(time.UnixMilli(item.UpdatedAt)))
	}
	return text.String()
}

func textTime(at time.Time) string { return at.UTC().Format(time.RFC3339) }
