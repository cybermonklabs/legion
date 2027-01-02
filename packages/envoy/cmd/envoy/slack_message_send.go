package main

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/spf13/cobra"
)

func addSlackMessageSend(program *clikit.Program, parent *cobra.Command) {
	cmd := &cobra.Command{Use: "send", Short: "Post a message to a Slack channel or thread.", RunE: runSlackMessageSend}
	clikit.AddOutputFlags(cmd)
	messageFlags(cmd)
	cmd.Flags().String("channel", "", "Slack channel ID")
	cmd.Flags().String("thread-ts", "", "Timestamp of the Slack message to reply to")
	_ = cmd.MarkFlagRequired("channel")
	cmd.Args = slackArgs
	parent.AddCommand(cmd)
	program.Declare(cmd, clikit.Declaration{
		Kind: clikit.Composite, Source: "local", Right: clikit.NoRight,
		Description:  "Post to the named Slack channel. Give --thread-ts to reply to a message there. This does not publish to an Envoy topic. Use topic publish for Envoy subscriptions.",
		Input:        "Use --message-file PATH to read the body, or --message-file - to read stdin once. Use --message TEXT only outside an agent session. Inline bodies can be expanded by the shell before Envoy sees them.",
		Output:       "The channel and timestamp of the posted Slack message.",
		Fields:       []string{"channel", "ts", "thread_ts"},
		OutputSchema: object([]string{"channel", "ts"}, map[string]any{"channel": text(), "ts": text(), "thread_ts": text()}),
		Errors:       "The credential was unavailable or Slack refused the post, or transport failed.",
		Authority:    "Uses the broker secret named by SLACK_POST_SECRET_NAME with permission to post to the channel.",
		Examples:     []clikit.Example{{Command: "envoy slack message send --channel C01234567 --message-file -", Class: "fake"}},
		Marks:        clikit.Marks{Writes: true, Idempotent: false},
		ExitCodes:    []clikit.Exit{{Code: outcomeUnknown, Meaning: "The message may have been posted: Slack or the poster gave no answer that says it was not. Posting it again may post it twice."}},
		Flags:        messageFlagDetails(),
	})
}

func slackArgs(cmd *cobra.Command, _ []string) error {
	problems := bodyProblems(cmd, true)
	if channel, _ := cmd.Flags().GetString("channel"); cmd.Flags().Changed("channel") && channel == "" {
		problems = append(problems, "--channel needs a channel ID.")
	}
	if thread, _ := cmd.Flags().GetString("thread-ts"); cmd.Flags().Changed("thread-ts") && thread == "" {
		problems = append(problems, "--thread-ts needs a message timestamp.")
	}
	return usageProblems(problems)
}
