package main

import (
	"errors"
	"runtime/debug"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/buildversion"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

func newProgram(table []clikit.MigrationRow) *clikit.Program {
	plantRead("constructor")
	root := &cobra.Command{Use: "envoy", Short: "Find Envoy sessions and exchange messages"}
	program := &clikit.Program{
		Root: root, Version: buildversion.String(), Build: buildversion.Current(), Settings: &settings,
		Environment: environmentHelp, OutputHelp: outputHelp, Migration: table, VersionJSON: versionJSON,
	}
	session := group(root, "session", "Find sessions and send direct messages")
	topic := group(root, "topic", "Publish messages and manage topic subscriptions")
	inbox := group(root, "inbox", "Read received messages")
	role := group(root, "role", "Look up and claim roles")
	config := group(root, "config", "Inspect Envoy's settings")
	slack := group(root, "slack", "Use the Slack integration")
	message := group(slack, "message", "Send Slack messages")

	addSessionList(program, session)
	addSessionView(program, session)
	addSessionSend(program, session)
	addSessionBroadcast(program, session)
	addTopicPublish(program, topic)
	addTopicFollow(program, topic)
	addTopicUnfollow(program, topic)
	addTopicList(program, topic)
	addInboxView(program, inbox)
	addRoleView(program, role)
	addRoleClaim(program, role)
	addConfigView(program, config)
	addConfigCheck(program, config)
	addMCPServe(program, root)
	addSlackMessageSend(program, message)
	addSlackPosterServe(program, root)

	for _, path := range [][]string{{"session", "send"}, {"topic", "publish"}, {"session", "broadcast"}} {
		if cmd, _, err := root.Find(path); err == nil {
			retireSource(cmd, table)
		}
	}
	role.Flags().Bool("json", false, "")
	_ = role.Flags().MarkHidden("json")
	program.Retired = retiredCommand(table)
	program.GroupError = groupRefusal(root, table)
	program.Prepare()
	role.RunE = func(*cobra.Command, []string) error { return clikit.Usage(noRole) }
	flagError := root.FlagErrorFunc()
	root.SetFlagErrorFunc(func(cmd *cobra.Command, err error) error {
		var unknown *pflag.NotExistError
		if errors.As(err, &unknown) && unknown.GetSpecifiedName() == "source" && unknown.GetSpecifiedShortnames() == "" {
			return clikit.Usage("Unknown flag --source. Envoy sends every message as source agent.")
		}
		return flagError(cmd, err)
	})
	plantParseRead(root)
	return program
}

var settings clikit.Settings

func group(parent *cobra.Command, name, summary string) *cobra.Command {
	command := &cobra.Command{Use: name, Short: summary}
	parent.AddCommand(command)
	return command
}

type mcpVersions struct {
	SDK              string   `json:"go_sdk"`
	ProtocolVersions []string `json:"protocol_versions"`
}

type versionObject struct {
	Name    string             `json:"name"`
	Version string             `json:"version"`
	Build   buildversion.Build `json:"build"`
	MCP     mcpVersions        `json:"mcp"`
}

func versionJSON() any {
	sdk := ""
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, dep := range info.Deps {
			if dep.Path == "github.com/modelcontextprotocol/go-sdk" {
				sdk = dep.Version
			}
		}
	}
	return versionObject{Name: "envoy", Version: buildversion.String(), Build: buildversion.Current(), MCP: mcpVersions{SDK: sdk, ProtocolVersions: mcp.SupportedProtocolVersions()}}
}
