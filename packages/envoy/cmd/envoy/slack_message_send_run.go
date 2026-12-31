package main

import (
	"fmt"
	"os"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/slackpost"
	"github.com/spf13/cobra"
)

func runSlackMessageSend(cmd *cobra.Command, _ []string) error {
	ops, err := newOps(cmd)
	if err != nil {
		return err
	}
	text, err := messageText(cmd, ops)
	if err != nil {
		return err
	}
	envoy, err := os.Executable()
	if err != nil {
		return opsFailure(&slackpost.Error{Code: slackpost.PosterMissing, Outcome: slackpost.NotPosted,
			Detail: "envoy could not find its own program to run as the poster child (" + err.Error() + "); nothing was posted"})
	}
	channel, _ := cmd.Flags().GetString("channel")
	thread, _ := cmd.Flags().GetString("thread")
	posted, err := slackpost.Post(cmd.Context(),
		slackpost.Environment{Lookup: settings.Lookup, Poster: slackpost.PosterCommand(envoy)},
		slackpost.Request{Channel: channel, Thread: thread, Text: text})
	if err != nil {
		return opsFailure(err)
	}
	line := fmt.Sprintf("Posted message %s in Slack channel %s.\n", posted.TS, posted.Channel)
	if posted.Thread != "" {
		line = fmt.Sprintf("Posted reply %s in Slack channel %s, thread %s.\n", posted.TS, posted.Channel, posted.Thread)
	}
	return emitValue(cmd, clikit.Composite, posted, line)
}
