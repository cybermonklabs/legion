// Package envoytools is Envoy's tool catalogue: the Model Context Protocol tools of Envoy's
// messaging operations, for an agent without a shell. envoy mcp serve serves it on stdin and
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
// and registers nothing: the local tools refuse with NO_SOCKET and send nothing, envoy_whoami
// gives the session that the session predicate finds, with the machine and directory that the
// environment names, and sends nothing, and the others call only the listener routes
// POST /v1/messages/send, POST /v1/messages/publish, GET /v1/sessions and GET /v1/roles/<role>,
// with the caller's bearer or broker credential.
//
// With Envoy off, the server lists no tool and answers every tool call with the JSON-RPC error
// "Envoy is off for this session: <why>".
//
// A result is one text item that holds compact JSON. A failure is an error result whose one text
// item is the command's problem in its text form (clikit/problem). A call to a tool that the
// catalogue does not hold is the MCP SDK's JSON-RPC error for an unknown tool. Arguments the tool
// does not name are ignored; arguments that do not fit refuse the call before any request, with
// one line for each problem. A call with no arguments member is one such problem. A call whose
// arguments are null or not an object is a JSON-RPC internal error with no result. The package
// links no command framework.
package envoytools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sjawhar/envoy/agentsession"
	"github.com/sjawhar/envoy/agentsocket"
	"github.com/sjawhar/envoy/clikit/problem"
	"github.com/sjawhar/envoy/envoyops"
	"github.com/sjawhar/envoy/envoysettings"
	"github.com/sjawhar/envoy/listenerclient"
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
func Tools() []Tool {
	out := make([]Tool, 0, len(catalogue))
	for _, s := range catalogue {
		out = append(out, s.tool())
	}
	return out
}

// Options is what a server needs besides MCP: the caller's environment for the operations, the
// environment slack_post posts with, and the version the server gives MCP clients.
type Options struct {
	Config  envoyops.Config
	Slack   slackpost.Environment
	Version string
}

// NewServer makes the server for the caller that options.Config describes. Its error is
// envoyops.New's: the Go harness kind without an agent socket.
func NewServer(options Options) (*mcp.Server, error) {
	if options.Config.Lookup == nil {
		options.Config.Lookup = func(string) (string, bool) { return "", false }
	}
	ops, err := envoyops.New(options.Config)
	if err != nil {
		return nil, err
	}
	implementation := &mcp.Implementation{Name: "envoy", Version: options.Version}
	serverOptions := &mcp.ServerOptions{Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}}}
	off := offReason(options.Config)
	if off == "" {
		serverOptions.Instructions = instructions
	}
	server := mcp.NewServer(implementation, serverOptions)
	if off != "" {
		refusal := "Envoy is off for this session: " + off
		server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
			return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
				if method == "tools/call" {
					return nil, &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: refusal}
				}
				return next(ctx, method, req)
			}
		})
		return server, nil
	}
	detection := ops.Detection()
	c := &caller{ops: ops, config: options.Config, slack: options.Slack, socket: detection.Socket != "", named: detection.Socket != "" || detection.Session != "", reason: detection.Reason}
	for _, s := range catalogue {
		tool := s.tool()
		server.AddTool(&mcp.Tool{Name: tool.Name, Description: tool.Description, InputSchema: tool.Input}, c.handler(s))
	}
	return server, nil
}

func offReason(config envoyops.Config) string {
	settings, err := envoysettings.Load(config.Lookup, config.SettingsPath)
	if err != nil {
		return err.Error()
	}
	if !settings.Enabled {
		return settings.OffReason
	}
	return ""
}

type spec struct {
	name        string
	command     []string
	local       bool
	description string
	fields      []field
	keyed       bool
	check       func(arguments) []issue
	call        func(context.Context, *caller, arguments) (any, error)
}

func (s spec) tool() Tool {
	return Tool{Name: s.name, Command: slices.Clone(s.command), Local: s.local, Description: s.description, Input: schema(s.fields)}
}

type caller struct {
	ops    *envoyops.Ops
	config envoyops.Config
	slack  slackpost.Environment
	socket bool
	named  bool
	reason string
}

func (c *caller) handler(s spec) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var raw json.RawMessage
		if req != nil && req.Params != nil {
			raw = req.Params.Arguments
		}
		if trimmed := bytes.TrimSpace(raw); len(trimmed) > 0 && trimmed[0] != '{' {
			return nil, &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: s.name + " was not called: its arguments are " + describe(trimmed) + ", not an object"}
		}
		args, issues := decode(s, raw)
		if len(issues) == 0 && s.check != nil {
			issues = s.check(args)
		}
		if len(issues) == 0 && s.keyed && args.has("idempotency_key") {
			problems, err := repeatableKey(ctx, c, args.text("idempotency_key"))
			if err != nil {
				return c.problemResult(s, envoyops.Problem(err)), nil
			}
			for _, p := range problems {
				issues = append(issues, issue{path: []any{"idempotency_key"}, code: custom, message: p})
			}
		}
		if len(issues) > 0 {
			return failure(inputText(s.name, issues)), nil
		}
		if s.local && !c.socket {
			return c.problemResult(s, envoyops.Problem(&envoyops.Error{
				Code:    envoyops.CodeNoSocket,
				Detail:  "the tool " + s.name + " needs this session's local registration, and " + agentsession.SocketVar + " names no agent socket, so it sent nothing: " + c.reason,
				Applied: listenerclient.AppliedNo,
			})), nil
		}
		value, err := s.call(ctx, c, args)
		var refusal problemError
		switch {
		case errors.As(err, &refusal):
			return c.problemResult(s, refusal.Problem), nil
		case err != nil && ctx.Err() != nil:
			return c.problemResult(s, cancelled(envoyops.Problem(err))), nil
		case err != nil:
			return c.problemResult(s, envoyops.Problem(err)), nil
		}
		return success(value), nil
	}
}

const uncertainPublish = "Check whether the message arrived before publishing again: a new publish uses a new key."

func cancelled(p problem.Problem) problem.Problem {
	return problem.Problem{Code: "CANCELLED", Detail: "The client cancelled the call before it finished.", Applied: p.Applied, IdempotencyKey: p.IdempotencyKey,
		InvocationID: p.InvocationID, Steps: p.Steps, Hint: p.Hint}
}

func (c *caller) problemResult(s spec, p problem.Problem) *mcp.CallToolResult {
	if s.name == "envoy_publish" && p.Applied == problem.AppliedUnknown {
		p.Hint = uncertainPublish
	}
	return failure(problemText(p))
}

type problemError struct{ problem.Problem }

func (e problemError) Error() string { return e.Detail }

func success(value any) *mcp.CallToolResult {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return failure(problemText(problem.Problem{Code: "INVALID_ANSWER", Detail: "The result could not be encoded."}))
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: strings.TrimSuffix(out.String(), "\n")}}}
}

func failure(text string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}, IsError: true}
}

func problemText(p problem.Problem) string {
	var out bytes.Buffer
	_ = problem.Write(&out, false, p)
	return strings.TrimSuffix(out.String(), "\n")
}

func message(a arguments, key string) envoyops.Message {
	return envoyops.Message{
		Text: a.text("message"), IdempotencyKey: key, InReplyTo: a.optional("in_reply_to"), Supersedes: a.optional("supersedes"),
		Urgency: a.optional("urgency"), ExpectsReply: a.raw("expects_reply"), ExpiresAt: a.integer("expires_at"),
	}
}

var sendKey = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

const keyRule = "idempotency_key must be the key an unconfirmed send named, a lower-case UUID"

func repeatableKey(ctx context.Context, c *caller, key string) ([]string, error) {
	if sendKey.MatchString(key) {
		return nil, nil
	}
	grant := ""
	if c.socket {
		self, err := c.ops.ViewSelf(ctx)
		if err != nil {
			return nil, err
		}
		if self.Socket != nil && self.Socket.ReplyGrant != nil {
			grant = agentsocket.GrantIdempotencyKey(*self.Socket.ReplyGrant)
		}
		if grant != "" && key == grant {
			return nil, nil
		}
	}
	value, _ := json.Marshal(key)
	if grant == "" {
		return []string{keyRule + "; got " + string(value)}, nil
	}
	granted, _ := json.Marshal(grant)
	return []string{keyRule + ", or this turn's reply grant key " + string(granted) + "; got " + string(value)}, nil
}

func checkBroadcast(a arguments) []issue {
	var issues []issue
	refuse := func(message string) { issues = append(issues, issue{path: []any{}, code: custom, message: message}) }
	machine := a.text("machine")
	switch {
	case a.has("machine") && strings.TrimSpace(machine) == "":
		refuse("machine needs a machine ID.")
	case machine != "" && a.flag("all_machines"):
		refuse("Choose machine or all_machines.")
	case a.flag("local") && machine != "":
		refuse("Choose local or machine.")
	case a.flag("local") && a.flag("all_machines"):
		refuse("Choose local or all_machines.")
	}
	switch {
	case !a.flag("dry_run") && !a.has("message"):
		issues = append(issues, issue{path: []any{"message"}, code: invalidType, expected: "string"})
	case !a.flag("dry_run") && a.text("message") == "":
		issues = append(issues, issue{path: []any{"message"}, code: tooSmall, limit: 1})
	}
	if a.has("invocation_id") {
		if _, err := uuid.Parse(a.text("invocation_id")); err != nil {
			refuse("invocation_id must be a UUID.")
		}
	}
	return issues
}

func callSubscribe(ctx context.Context, c *caller, a arguments) (any, error) {
	if len(a.texts("topics")) == 0 {
		self, err := c.ops.ViewSelf(ctx)
		if err != nil {
			return nil, err
		}
		return subscribed{interestRow: rowOf(self.Socket)}, nil
	}
	result, err := c.ops.Follow(ctx, a.texts("topics"))
	if err != nil {
		return nil, err
	}
	answer := result.Answer
	if answer.RegistrationError != "" {
		return registrationFailed{Added: list(answer.Added), RegistrationError: answer.RegistrationError}, nil
	}
	return subscribed{interestRow: rowOf(result.Session, answer.Added...), Warnings: answer.Warnings, Refused: answer.Refused}, nil
}

func callUnsubscribe(ctx context.Context, c *caller, a arguments) (any, error) {
	if a.has("topics") && len(a.texts("topics")) == 0 {
		if _, err := c.ops.ViewSelf(ctx); err != nil {
			return nil, err
		}
		return unsubscribed{Removed: []string{}, Kept: []string{}}, nil
	}
	result, err := c.ops.Unfollow(ctx, envoyops.UnfollowInput{Topics: a.texts("topics"), All: !a.has("topics")})
	if err != nil {
		return nil, err
	}
	return unsubscribed{Removed: list(result.Answer.Removed), Kept: list(result.Answer.Kept), RegistrationError: result.Answer.RegistrationError}, nil
}

func callList(ctx context.Context, c *caller, _ arguments) (any, error) {
	self, err := c.ops.ViewSelf(ctx)
	if err != nil {
		return nil, err
	}
	out := listed{interestRow: rowOf(self.Socket), Interests: []agentsocket.Topic{}}
	if self.Socket != nil {
		out.Interests = list(self.Socket.Topics)
		out.Refused = self.Socket.Refused
		out.RegistrationError = self.Socket.RegistrationError
	}
	return out, nil
}

func callInbox(ctx context.Context, c *caller, _ arguments) (any, error) {
	answer, err := c.ops.Inbox(ctx, 50)
	if err != nil {
		return nil, err
	}
	var out []any
	for _, m := range answer.Messages {
		out = append(out, delivery{EventID: m.ID, At: m.At, From: m.From, Summary: m.Text, Topic: m.Topic, State: m.State})
	}
	return list(out), nil
}

func callSend(ctx context.Context, c *caller, a arguments) (any, error) {
	target := a.text("session_id")
	result, err := c.ops.Send(ctx, envoyops.SendInput{Session: target, Message: message(a, a.text("idempotency_key"))})
	var refusal *listenerclient.Error
	if errors.As(err, &refusal) {
		switch refusal.Code {
		case "KEY_TAKEN":
			return keyTakenOf(result.Raw, "envoy_send"), nil
		case "KEPT":
			if refusal.Kept == nil || refusal.Kept.EventID == "" {
				return nil, &listenerclient.Error{Code: "INVALID_ANSWER", Detail: "the listener kept the message, and its receipt could not be read", Status: refusal.Status, Applied: listenerclient.AppliedAnswerLost, IdempotencyKey: refusal.IdempotencyKey}
			}
			return keptOf(*refusal.Kept, target), nil
		}
	}
	if err != nil {
		return nil, err
	}
	if result.Value.EventID == "" {
		return nil, noEventID(result.Status, a.text("idempotency_key"))
	}
	return sentOf(result.Value, target), nil
}

func noEventID(status int, key string) error {
	return &listenerclient.Error{Code: "INVALID_ANSWER", Detail: "the listener's answer names no event_id", Status: status, Applied: listenerclient.AppliedAnswerLost, IdempotencyKey: key}
}

func callPublish(ctx context.Context, c *caller, a arguments) (any, error) {
	result, err := c.ops.Publish(ctx, envoyops.PublishInput{Topic: a.text("topic"), Message: message(a, "")})
	var refusal *listenerclient.Error
	if errors.As(err, &refusal) {
		switch refusal.Code {
		case "KEY_TAKEN":
			return keyTakenOf(result.Raw, "envoy_publish"), nil
		case "KEPT":
			if result.Value.EventID == "" {
				return nil, noEventID(refusal.Status, refusal.IdempotencyKey)
			}
			return publishedOf(result.Value, c.named), nil
		}
	}
	if err != nil {
		return nil, err
	}
	if result.Value.EventID == "" {
		return nil, noEventID(result.Status, "")
	}
	return publishedOf(result.Value, c.named), nil
}

func callRoleSet(ctx context.Context, c *caller, a arguments) (any, error) {
	result, err := c.ops.ClaimRole(ctx, a.text("role"))
	if err != nil {
		return nil, err
	}
	self, err := c.ops.ViewSelf(ctx)
	if err != nil {
		p := envoyops.Problem(err)
		p.Applied = problem.AppliedYes
		return nil, problemError{p}
	}
	return claimed{interestRow: rowOf(self.Socket), Role: result.Answer.Role, Released: result.Answer.Released, Warnings: result.Answer.Warnings}, nil
}

func callRoleGet(ctx context.Context, c *caller, a arguments) (any, error) {
	lookup, err := c.ops.ViewRole(ctx, a.text("role"))
	if err != nil {
		return nil, err
	}
	if lookup.Holder == nil {
		return nil, &listenerclient.Error{Code: "INVALID_ANSWER", Detail: "the listener returned an unreadable role answer", Applied: listenerclient.AppliedNo}
	}
	return roleHolderOf(*lookup.Holder), nil
}

func callWhoami(ctx context.Context, c *caller, _ arguments) (any, error) {
	if !c.socket {
		return c.detectedSelf(ctx)
	}
	self, err := c.ops.ViewSelf(ctx)
	if err != nil {
		return nil, err
	}
	out := whoami{SessionID: self.ReplyAddress}
	if self.Socket != nil {
		out.MachineID, out.Dir = self.Socket.MachineID, self.Socket.Dir
	}
	return out, nil
}

func (c *caller) detectedSelf(ctx context.Context) (any, error) {
	session := c.ops.Detection().Session
	if session == "" {
		_, err := c.ops.ViewSelf(ctx)
		return nil, err
	}
	return whoami{SessionID: session, MachineID: c.machine(), Dir: c.dir()}, nil
}

func (c *caller) machine() string {
	for _, name := range []string{"ENVOY_MACHINE_ID", "AGENTBOX_HOST"} {
		if value, _ := c.config.Lookup(name); value != "" {
			return value
		}
	}
	hostname := c.config.Hostname
	if hostname == nil {
		hostname = os.Hostname
	}
	name, _ := hostname()
	return name
}

func (c *caller) dir() string {
	if value, _ := c.config.Lookup("CLAUDE_PROJECT_DIR"); strings.TrimSpace(value) != "" {
		return value
	}
	dir, _ := os.Getwd()
	return dir
}

func callSessions(ctx context.Context, c *caller, a arguments) (any, error) {
	all, err := c.ops.ListAllSessions(ctx, envoyops.SessionFilter{Dir: a.text("dir"), Title: a.text("title"), Subagents: true, Untitled: true, IncludeUnresponsive: true})
	if err != nil {
		return nil, err
	}
	machine := a.text("machine")
	out := []sessionItem{}
	for _, s := range all.Items {
		if machine == "" || s.Host == machine || s.MachineID == machine || s.MachineLabel == machine {
			out = append(out, sessionItemOf(s))
		}
	}
	return out, nil
}

func callSlackPost(ctx context.Context, c *caller, a arguments) (any, error) {
	if c.socket {
		if _, err := c.ops.ViewSelf(ctx); err != nil {
			return nil, err
		}
	}
	posted, err := slackpost.Post(ctx, c.slack, slackpost.Request{Channel: a.text("channel"), Thread: a.text("thread_ts"), Text: a.text("text")})
	if err != nil {
		return nil, err
	}
	return slackPosted{Channel: posted.Channel, Thread: posted.Thread, TS: posted.TS}, nil
}

func broadcastInput(a arguments) envoyops.BroadcastInput {
	return envoyops.BroadcastInput{
		Filter: envoyops.SessionFilter{
			Machine: a.text("machine"), Local: a.flag("local"), Dir: a.text("dir"), Title: a.text("title"), Untitled: a.flag("untitled"),
		},
		AllMachines: a.flag("all_machines"), InvocationID: a.text("invocation_id"), Message: envoyops.Message{Text: a.text("message")},
	}
}

func callBroadcast(ctx context.Context, c *caller, a arguments) (any, error) {
	if a.flag("dry_run") {
		return c.ops.PreviewBroadcast(ctx, broadcastInput(a))
	}
	return c.ops.Broadcast(ctx, broadcastInput(a))
}
