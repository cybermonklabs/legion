package main

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/slackpost"
	"github.com/spf13/cobra"
)

func runSlackPosterServe(cmd *cobra.Command, _ []string) error {
	userAgent := clikit.UserAgent(cmd, cmd.Root().Version)
	if err := slackpost.Serve(cmd.Context(), settings.Lookup, userAgent, cmd.InOrStdin(), cmd.OutOrStdout()); err != nil {
		return clikit.Failure(clikit.Problem{Code: "FAILED", Detail: "The Slack poster could not write its answer to stdout: " + err.Error() + "."})
	}
	return nil
}
