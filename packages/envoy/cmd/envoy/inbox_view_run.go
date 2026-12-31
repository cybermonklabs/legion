package main

import (
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/agentsocket"
	"github.com/sjawhar/envoy/clikit"
	"github.com/spf13/cobra"
)

func runInboxView(cmd *cobra.Command, _ []string) error {
	ops, err := newOps(cmd)
	if err != nil {
		return err
	}
	limit, _ := cmd.Flags().GetInt("limit")
	answer, err := ops.Inbox(cmd.Context(), limit)
	if err != nil {
		return opsFailure(err)
	}
	if answer.Messages == nil {
		answer.Messages = []agentsocket.Message{}
	}
	var text strings.Builder
	for _, message := range answer.Messages {
		fmt.Fprintf(&text, "%s %s %s: %s\n", message.At, message.From, message.Topic, message.Text)
	}
	if len(answer.Messages) == 0 {
		text.WriteString("No messages.\n")
	}
	return emitValue(cmd, clikit.Composite, answer, text.String())
}
