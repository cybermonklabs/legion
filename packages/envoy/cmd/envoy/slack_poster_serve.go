package main

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/spf13/cobra"
)

func addSlackPosterServe(program *clikit.Program, root *cobra.Command) {
	parent := group(root, "slack-poster", "Run the Slack poster child")
	cmd := &cobra.Command{Use: "serve", Short: "Post one Slack message as the poster child of slack_post.", RunE: runSlackPosterServe}
	parent.AddCommand(cmd)
	program.Declare(cmd, clikit.Declaration{
		Kind: clikit.Protocol, Source: "local",
		Description: "The poster child that agent-secrets runs for slack message send and slack_post, with the bot token in SLACK_POST_BOT_TOKEN. " +
			"It reads conversations.info to refuse a direct message, then posts with chat.postMessage. Run it only through agent-secrets.",
		Input:     `One JSON object on stdin: {"api","channel","thread_ts","text"}.`,
		Output:    "One JSON line on stdout, with the token replaced by [redacted]: the posted message's ts and channel, or why nothing was posted or the post may have landed.",
		Errors:    "If writing the answer fails, the command exits 1 and prints the reason on stderr. Otherwise it writes one answer line on stdout and exits 0.",
		Authority: "Uses the Slack bot token that agent-secrets puts in SLACK_POST_BOT_TOKEN.",
		Examples: []clikit.Example{{
			Command: "envoy slack-poster serve",
			Class:   "syntax", Reason: "Run only through agent-secrets, which puts the token in SLACK_POST_BOT_TOKEN.",
		}},
		Marks: clikit.Marks{Writes: true, EntryPoint: true},
	})
}
