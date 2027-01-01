package main

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/envoyops"
	"github.com/spf13/cobra"
)

func runTopicUnfollow(cmd *cobra.Command, args []string) error {
	ops, err := newOps(cmd)
	if err != nil {
		return err
	}
	in := envoyops.UnfollowInput{Topics: args}
	in.All, _ = cmd.Flags().GetBool("all")
	result, err := ops.Unfollow(cmd.Context(), in)
	if err != nil {
		return opsFailure(err)
	}
	answer := result.Answer
	if answer.Removed == nil {
		answer.Removed = []string{}
	}
	if answer.Kept == nil {
		answer.Kept = []string{}
	}
	var text answerText
	text.list("Removed", answer.Removed)
	text.list("Kept", answer.Kept)
	if len(answer.Removed) == 0 && len(answer.Kept) == 0 {
		text.line("No topic was removed.")
	}
	if err := emitValue(cmd, clikit.Composite, answer, text.String()); err != nil {
		return err
	}
	return registrationNote(cmd, answer.RegistrationError)
}
