package main

import (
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
	answer := result.Answer
	if answer.Warnings == nil {
		answer.Warnings = []string{}
	}
	var text answerText
	text.line("Claimed " + answer.Role)
	text.field("Released", answer.Released)
	text.list("Warning", answer.Warnings)
	return emitValue(cmd, clikit.Composite, answer, text.String())
}
