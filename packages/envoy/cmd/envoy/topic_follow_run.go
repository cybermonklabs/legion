package main

import (
	"fmt"

	"github.com/sjawhar/envoy/clikit"
	"github.com/spf13/cobra"
)

func runTopicFollow(cmd *cobra.Command, args []string) error {
	ops, err := newOps(cmd)
	if err != nil {
		return err
	}
	result, err := ops.Follow(cmd.Context(), args)
	if err != nil {
		return opsFailure(err)
	}
	answer := result.Answer
	var text answerText
	text.list("Added", answer.Added)
	text.list("Already followed", answer.Already)
	for _, refused := range answer.Refused {
		text.line("Refused: " + refused.Topic + " (" + refused.Reason + ")")
	}
	text.list("Warning", answer.Warnings)
	if err := emitValue(cmd, clikit.Composite, answer, text.String()); err != nil {
		return err
	}
	return registrationNote(cmd, answer.RegistrationError)
}

func registrationNote(cmd *cobra.Command, problem string) error {
	if problem == "" {
		return nil
	}
	_, err := fmt.Fprintf(cmd.ErrOrStderr(), "registration_error: %s\n", problem)
	return err
}
