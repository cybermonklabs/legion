package main

import (
	"encoding/json"

	"github.com/sjawhar/envoy/clikit"
	"github.com/spf13/cobra"
)

func runRoleClaim(cmd *cobra.Command, args []string) error {
	ops, err := newOps(cmd)
	if err != nil {
		return err
	}
	result, err := ops.ClaimRole(cmd.Context(), args[0])
	if err != nil {
		return opsFailure(err)
	}
	view := map[string]any{}
	if result.Listener != nil {
		_ = json.Unmarshal(result.Listener.Raw, &view)
	}
	answer := result.Answer
	if answer.Warnings == nil {
		answer.Warnings = []string{}
	}
	view["role"], view["warnings"] = answer.Role, answer.Warnings
	if answer.Released != "" {
		view["released"] = answer.Released
	}
	var text answerText
	text.line("Claimed " + answer.Role)
	text.field("Released", answer.Released)
	text.list("Warning", answer.Warnings)
	if result.Listener == nil {
		return emitValue(cmd, clikit.Composite, answer, text.String())
	}
	return emitValue(cmd, clikit.Composite, view, text.String())
}
