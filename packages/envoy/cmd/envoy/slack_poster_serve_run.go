package main

import (
	"github.com/sjawhar/envoy/slackpost"
	"github.com/spf13/cobra"
)

func runSlackPosterServe(cmd *cobra.Command, _ []string) error {
	_ = slackpost.Serve(cmd.Context(), settings.Lookup, cmd.InOrStdin(), cmd.OutOrStdout())
	return nil
}
