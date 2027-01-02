package main

import (
	"errors"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/envoyops"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/spf13/cobra"
)

func runTopicPublish(cmd *cobra.Command, args []string) error {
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
	in := envoyops.PublishInput{Topic: args[0], Message: messageFields(cmd, text, key)}
	if cmd.Flags().Changed("keep") {
		keep, _ := cmd.Flags().GetBool("keep")
		in.Keep = &keep
	}
	if cmd.Flags().Changed("payload-json") {
		payload, _ := cmd.Flags().GetString("payload-json")
		in.Payload = &payload
	}
	result, err := ops.Publish(cmd.Context(), in)
	if envoyops.Stored(err) {
		return emit(cmd, clikit.Resource, result.Raw, storedText(result.Raw, args[0]))
	}
	if err != nil {
		return publishFailure(args[0], opsFailure(err))
	}
	shown := fmt.Sprintf("Published %s to %s\n", result.Value.EventID, args[0])
	if recipients := result.Value.Recipients; recipients != nil {
		shown = fmt.Sprintf("Published %s to %s: %d recipients\n", result.Value.EventID, args[0], *recipients)
	}
	return emit(cmd, clikit.Resource, result.Raw, shown)
}

func publishFailure(topic string, err error) error {
	var refusal *clikit.CommandError
	if !strings.HasPrefix(topic, contracts.AgentTopicPrefix) || !errors.As(err, &refusal) || refusal.Problem.Applied != clikit.AppliedNo {
		return err
	}
	hint := "Send a direct message to an agent session with envoy session send SESSION."
	if refusal.Problem.Hint != "" {
		hint = refusal.Problem.Hint + "\n" + hint
	}
	refusal.Problem.Hint = hint
	return refusal
}
