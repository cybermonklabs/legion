package main

import (
	"fmt"
	"os"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/slackpost"
	"github.com/spf13/cobra"
)

func runSlackMessageSend(cmd *cobra.Command, _ []string) error {
	thread, _ := cmd.Flags().GetString("thread")
	if cmd.Flags().Changed("thread") && thread == "" {
		return clikit.Usage("Give --thread a message timestamp, or omit it to post a new message.")
	}
	ops, err := newOps(cmd)
	if err != nil {
		return err
	}
	text, err := messageText(cmd, ops)
	if err != nil {
		return err
	}
	env, err := slackEnvironment()
	if err != nil {
		return opsFailure(err)
	}
	channel, _ := cmd.Flags().GetString("channel")
	posted, err := slackpost.Post(cmd.Context(), env, slackpost.Request{Channel: channel, Thread: thread, Text: text})
	if err != nil {
		return opsFailure(err)
	}
	line := fmt.Sprintf("Posted message %s in Slack channel %s.\n", posted.TS, posted.Channel)
	if posted.Thread != "" {
		line = fmt.Sprintf("Posted reply %s in Slack channel %s, thread %s.\n", posted.TS, posted.Channel, posted.Thread)
	}
	return emitValue(cmd, clikit.Composite, posted, line)
}

func slackEnvironment() (slackpost.Environment, error) {
	executable, err := os.Executable()
	if err != nil {
		return slackpost.Environment{}, &slackpost.Error{Code: slackpost.PosterMissing, Outcome: slackpost.NotPosted,
			Detail: "envoy could not find its own program to run as the poster child (" + err.Error() + "); nothing was posted"}
	}
	return slackpost.Environment{Lookup: settings.Lookup, Poster: slackpost.PosterCommand(executable)}, nil
}
