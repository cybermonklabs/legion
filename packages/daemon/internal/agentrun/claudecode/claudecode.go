// Package claudecode is the file of the agent program Claude Code: how it starts behind its ACP
// adapter (@agentclientprotocol/claude-agent-acp), and what the messages of the two mean.
package claudecode

import (
	acp "github.com/coder/acp-go-sdk"
)

// Settings are what a start of Claude Code needs. Each path is absolute, as the program sees it.
//
// Adapter is the command of the ACP adapter, and Claude the binary of Claude Code. Environment is
// the environment of the role, to which the package adds its own variables. Directory is the
// directory that the agent works in.
//
// ConfigDir is Claude Code's own directory, which holds the conversation and the skills of the role.
// Temporary is a private directory for sockets and temporary files. Its path is short, because
// Claude Code puts sockets below it. Socket is the path of the agent's socket.
//
// RoleText is the file with the role's text. Model is the model, or empty for the one of Claude
// Code's own settings. Plugins are the directories of the role's plugins, and ToolServers the only
// tool servers that the agent gets.
type Settings struct {
	Adapter     []string
	Claude      string
	Environment []string
	Directory   string
	ConfigDir   string
	Temporary   string
	Socket      string
	RoleText    string
	Model       string
	Plugins     []string
	ToolServers []acp.McpServer
}
