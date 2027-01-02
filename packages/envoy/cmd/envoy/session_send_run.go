package main

import (
	"fmt"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/envoyops"
	"github.com/spf13/cobra"
)

func runSessionSend(cmd *cobra.Command, args []string) error {
	key, err := idempotencyKey(cmd)
	if err != nil {
		return err
	}
	ops, err := newOps(cmd)
	if err != nil {
		return err
	}
	text, err := messageText(cmd, ops)
	if err != nil {
		return err
	}
	result, err := ops.Send(cmd.Context(), envoyops.SendInput{Session: args[0], Message: messageFields(cmd, text, key)})
	if envoyops.Stored(err) {
		return emit(cmd, clikit.Resource, result.Raw, storedText(result.Raw, args[0]))
	}
	if err != nil {
		return opsFailure(err)
	}
	return emit(cmd, clikit.Resource, result.Raw, fmt.Sprintf("Sent %s to %s (%s)\n", result.Value.EventID, result.Value.Recipient, result.Value.State))
}
