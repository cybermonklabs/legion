// Package envoytools is Envoy's tool catalogue: one Model Context Protocol tool for each operation
// of the envoy command, for an agent without a shell. envoy mcp serve serves it on stdin and
// stdout, and a harness may serve the same catalogue as its own tools.
//
// Tools lists the catalogue. NewServer makes an MCP server that serves it for one caller. The
// server makes the caller's envoyops.Ops once and keeps it for its lifetime, so the first session
// that the agent socket names stays the server's session, and a later change of session refuses
// every call. Each tool runs the operation of the command that Tool.Command names, under the same
// settings, session, credential, retry and Go harness rules.
//
// With ENVOY_AGENT_SOCKET, the local tools (Tool.Local) go to the agent socket, and the others go
// to the listener as the session that the socket names. Without it, the server starts no receiver
// and registers nothing: the local tools refuse with NO_SOCKET and send nothing, and the others
// call only the listener routes POST /v1/messages/send, POST /v1/messages/publish, GET /v1/sessions
// and GET /v1/roles/<role>, with the caller's bearer or broker credential.
//
// With Envoy off, the server lists no tool and answers every tool call with the JSON-RPC error
// "Envoy is off for this session: <why>".
//
// A result is one text item that holds compact JSON. A failure is an error result whose one text
// item is the command's problem in its text form (clikit/problem). Arguments the tool does not name
// are ignored; arguments that do not fit refuse the call before any request, with one line for
// each problem. The package links no command framework.
package envoytools

import (
	"encoding/json"
	"errors"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sjawhar/envoy/envoyops"
	"github.com/sjawhar/envoy/slackpost"
)

// Tool is one tool of the catalogue: its name, the envoy command it gives (the words after
// "envoy"), whether it needs the caller's local registration behind the agent socket, its
// description, and the JSON Schema of its arguments.
type Tool struct {
	Name        string
	Command     []string
	Local       bool
	Description string
	Input       json.RawMessage
}

// Tools is the catalogue, in a fixed order.
func Tools() []Tool { return nil }

// Options is what a server needs besides MCP: the caller's environment for the operations, the
// environment slack_post posts with, the version the server gives MCP clients, and the result
// forms it gives.
type Options struct {
	Config  envoyops.Config
	Slack   slackpost.Environment
	Version string
	Choices Choices
}

// Choices switches the server's results, one row of changes from today's tool results at a time.
// The zero value gives every change; a field set to true gives that row's alternative, which is
// today's form where today has one.
type Choices struct {
	// SubscribeWithoutRefusals: envoy_subscribe gives no refused member for topics Envoy refused.
	SubscribeWithoutRefusals bool
	// ListWithoutRefusals: envoy_list gives no refused or registrationError member.
	ListWithoutRefusals bool
	// InboxBareSender: envoy_inbox gives event_id, at, from and summary only, with the session id
	// alone in from for a message from a session.
	InboxBareSender bool
	// RoleSetWithoutRole: envoy_role_set gives no role or released member.
	RoleSetWithoutRole bool
	// WhoamiSession: envoy_whoami gives the session id, not the reply address the socket names.
	WhoamiSession bool
	// TodaysErrorTexts: refused arguments give the argument issues in JSON, an unknown tool is the
	// JSON-RPC error "Unsupported Envoy tool: <name>", and a failed operation gives one message line
	// with no code, applied or key lines.
	TodaysErrorTexts bool
	// SendKeptAsSent: envoy_send reports a message the listener kept as sent to a live session.
	SendKeptAsSent bool
	// BroadcastOnly: envoy_broadcast is the only tool beyond today's eleven.
	BroadcastOnly bool
	// LocalToolsNeedASocket: without an agent socket, the server does not list the local tools, and
	// a call of one is an unknown tool.
	LocalToolsNeedASocket bool
	// UnsubscribeKeptEmpty: envoy_unsubscribe gives an empty kept, whatever the socket kept.
	UnsubscribeKeptEmpty bool
}

// NewServer makes the server for the caller that options.Config describes.
func NewServer(options Options) (*mcp.Server, error) { return nil, errors.New("envoytools: not built") }
