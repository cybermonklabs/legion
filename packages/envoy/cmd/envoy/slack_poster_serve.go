package main

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/spf13/cobra"
)

func addSlackPosterServe(program *clikit.Program, root *cobra.Command) {
	group := &cobra.Command{Use: "slack-poster", Short: "Run the Slack poster child", Hidden: true}
	root.AddCommand(group)
	cmd := &cobra.Command{Use: "serve", Short: "Post one Slack message as the poster child of slack_post.", Hidden: true, RunE: runSlackPosterServe}
	group.AddCommand(cmd)
	program.Declare(cmd, clikit.Declaration{
		Kind: clikit.Protocol, Source: "local",
		Description: "The poster child that agent-secrets runs for slack message send and slack_post, with the bot token in SLACK_POST_BOT_TOKEN. " +
			"It reads conversations.info to refuse a direct message, then posts with chat.postMessage. Run it only through agent-secrets.",
		Input:     `One JSON object on stdin: {"api","channel","thread_ts","text"}.`,
		Output:    "One JSON line on stdout, with the token replaced by [redacted]: the posted message's ts and channel, or why nothing was posted or the post may have landed.",
		Errors:    "Every answer is a line on stdout, and the command exits 0.",
		Authority: "Uses the Slack bot token that agent-secrets puts in SLACK_POST_BOT_TOKEN.",
		Examples: []clikit.Example{{
			Command: "agent-secrets ACME_SLACK_BOT_TOKEN=SLACK_POST_BOT_TOKEN --reason 'slack_post: new message in Slack channel C01234567' --wait 0s -- envoy slack-poster serve",
			Class:   "syntax", Reason: "Posts to Slack with a released token; slack message send runs it.",
		}},
		Marks: clikit.Marks{Writes: true, Idempotent: false},
	})
}
