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
// each problem. A call without arguments reads them as {}, except envoy_unsubscribe, where {}
// removes every topic, which refuses it; null arguments refuse every call. The package links no
// command framework.
package envoytools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	"github.com/sjawhar/envoy/listenerwire"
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

// Tools is the catalogue, in a fixed order, as the zero Choices gives it.
func Tools() []Tool {
	out := make([]Tool, 0, len(catalogue))
	for _, s := range catalogue {
		out = append(out, s.tool(Choices{}))
	}
	return out
}

// Options is what a server needs besides MCP: the caller's environment for the operations, the
// environment slack_post posts with, the version the server gives MCP clients, and the result
// forms it gives.
type Options struct {
	Config  envoyops.Config
	Slack   slackpost.Environment
	Version string
	Choices Choices
}

// Choices picks one outcome of each proposal of the spec that changes the tools: rows P1 to P10
// of R17, with P6 and P8 in three parts each, and R15, R18, R41 and R42. The zero value is every
// yes. A field set to true is that proposal's no, which keeps today's form where today has one,
// with the tool's description in today's words:
//   - DeclineP1: envoy_subscribe gives the listener's interest record of the session with
//     warnings, one "refused TOPIC: REASON" line for each topic Envoy refused, and no refused.
//   - DeclineP2: envoy_list gives the listener's interest record, with its topics merged with the
//     topics the socket follows, and no refused or registrationError.
//   - DeclineP3: envoy_inbox gives event_id, at, from and summary only, with the session ID alone
//     in from for a message from a session.
//   - DeclineP4: envoy_role_set gives the listener's interest record with warnings and no role or
//     released, and a refusal of the socket gives the socket's error text alone.
//   - DeclineP5: envoy_whoami gives the owner session, not the reply address the socket names.
//   - DeclineP6a: refused arguments give zod's JSON issues, absent arguments are such an issue,
//     null arguments are a JSON-RPC error that holds the issue, an empty topics list changes
//     nothing, and a failed operation gives one message line with no code, applied or key lines;
//     for slack_post, the poster's message alone.
//   - DeclineP6b: envoy_send sends an idempotency_key that is not a lower-case UUID to the
//     listener, whose answer decides.
//   - DeclineP6c: a call to an unknown tool is the JSON-RPC error "Unsupported Envoy tool: <name>".
//   - DeclineP7: envoy_send reports a message the listener kept as sent to a live session.
//   - DeclineP8a, DeclineP8b, DeclineP8c: the server has no envoy_session_get, envoy_config_get
//     or envoy_config_check, and a call to it is a call to an unknown tool.
//   - DeclineP9: envoy_whoami without a socket gives the session that the session predicate finds.
//   - DeclineP10: envoy_unsubscribe gives an empty kept, whatever the socket kept.
//   - DeclineR15: the envoy_broadcast preview (dry_run) gives only its filters and reads nothing.
//   - DeclineR18: the server has no envoy_broadcast, and a call to it is a call to an unknown tool.
//   - DeclineR41: without a socket, envoy_subscribe, envoy_unsubscribe, envoy_list and
//     envoy_role_set use the listener's interest and role routes under the session's login;
//     envoy_inbox still refuses.
//   - DeclineR42: each result of envoy_subscribe, envoy_list and envoy_role_set that comes from
//     the socket adds updated_at from the listener's interest record.
//   - BroadcastOnly: envoy_broadcast is the only tool beyond today's eleven.
//   - LocalToolsNeedASocket: without an agent socket, the server does not list the local tools,
//     and a call of one is an unknown tool.
type Choices struct {
	DeclineP1             bool
	DeclineP2             bool
	DeclineP3             bool
	DeclineP4             bool
	DeclineP5             bool
	DeclineP6a            bool
	DeclineP6b            bool
	DeclineP6c            bool
	DeclineP7             bool
	DeclineP8a            bool
	DeclineP8b            bool
	DeclineP8c            bool
	DeclineP9             bool
	DeclineP10            bool
	DeclineR15            bool
	DeclineR18            bool
	DeclineR41            bool
	DeclineR42            bool
	BroadcastOnly         bool
	LocalToolsNeedASocket bool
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
	server := mcp.NewServer(&mcp.Implementation{Name: "envoy", Version: options.Version}, &mcp.ServerOptions{Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}}})
	if off := offReason(options.Config); off != "" {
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
	c := &caller{ops: ops, config: options.Config, slack: options.Slack, choices: options.Choices, socket: detection.Socket != "", named: detection.Socket != "" || detection.Session != "", reason: detection.Reason}
	served := map[string]bool{}
	for _, s := range catalogue {
		if (s.addition && c.choices.BroadcastOnly) || (s.local && !c.socket && c.choices.LocalToolsNeedASocket) {
			continue
		}
		tool := s.tool(c.choices)
		served[tool.Name] = true
		server.AddTool(&mcp.Tool{Name: tool.Name, Description: tool.Description, InputSchema: tool.Input}, c.handler(s))
	}
	if c.choices.DeclineP6a {
		server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
			return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
				call, ok := req.(*mcp.CallToolRequest)
				if !ok || method != "tools/call" || call.Params == nil {
					return next(ctx, method, req)
				}
				if string(bytes.TrimSpace(call.Params.Arguments)) == "null" {
					return nil, &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: zodText([]issue{{path: []any{"params", "arguments"}, code: invalidType, expected: "record", input: call.Params.Arguments}})}
				}
				if !served[call.Params.Name] {
					return nil, &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "Unsupported Envoy tool: " + call.Params.Name}
				}
				return next(ctx, method, req)
			}
		})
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
	name          string
	command       []string
	local         bool
	today         bool
	addition      bool
	description   string
	fields        []field
	absentRefusal string
	check         func(arguments) []string
	call          func(context.Context, *caller, arguments) (any, error)
	wordings      []wording
}

type wording struct {
	alternative   func(Choices) bool
	change, today string
}

func (s spec) tool(choices Choices) Tool {
	description := s.description
	for _, w := range s.wordings {
		if w.alternative(choices) {
			description = strings.Replace(description, w.change, w.today, 1)
		}
	}
	return Tool{Name: s.name, Command: slices.Clone(s.command), Local: s.local, Description: description, Input: schema(s.fields)}
}

type caller struct {
	ops     *envoyops.Ops
	config  envoyops.Config
	slack   slackpost.Environment
	choices Choices
	socket  bool
	named   bool
	reason  string
}

func (c *caller) handler(s spec) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var raw json.RawMessage
		if req != nil && req.Params != nil {
			raw = req.Params.Arguments
		}
		if c.choices.DeclineP6a && len(bytes.TrimSpace(raw)) == 0 {
			return failure(zodText([]issue{{path: []any{}, code: invalidType, expected: "object"}})), nil
		}
		args, issues := decode(s, raw)
		if len(issues) == 0 && s.check != nil && !(c.choices.DeclineP6a && s.today) {
			issues = checked(s.check(args))
		}
		if len(issues) > 0 {
			if c.choices.DeclineP6a {
				return failure(zodText(issues)), nil
			}
			return failure(inputText(s.name, issues)), nil
		}
		if s.local && !c.socket {
			return c.problemResult(s, args, envoyops.Problem(&envoyops.Error{
				Code:    envoyops.CodeNoSocket,
				Detail:  "the tool " + s.name + " needs this session's local registration, and " + agentsession.SocketVar + " names no agent socket, so it sent nothing: " + c.reason,
				Applied: listenerclient.AppliedNo,
			})), nil
		}
		value, err := s.call(ctx, c, args)
		var refusal problemError
		switch {
		case errors.As(err, &refusal):
			return c.problemResult(s, args, refusal.Problem), nil
		case err != nil && ctx.Err() != nil:
			return c.problemResult(s, args, cancelled(envoyops.Problem(err))), nil
		case err != nil:
			return c.problemResult(s, args, envoyops.Problem(err)), nil
		}
		return success(value), nil
	}
}

const (
	uncertainPublish    = "Check whether the message arrived before publishing again: a new publish uses a new key."
	incompleteBroadcast = "Send it again with the same invocation_id and inputs: each recipient's key comes from it, and the listener does not deliver one key twice."
)

func cancelled(p problem.Problem) problem.Problem {
	return problem.Problem{Code: "CANCELLED", Detail: "The client cancelled the call before it finished.", Applied: p.Applied, IdempotencyKey: p.IdempotencyKey,
		InvocationID: p.InvocationID, Steps: p.Steps, Hint: p.Hint}
}

func (c *caller) problemResult(s spec, a arguments, p problem.Problem) *mcp.CallToolResult {
	if s.name == "envoy_broadcast" && p.Code == "BROADCAST_INCOMPLETE" && p.Applied == problem.AppliedUnknown {
		p.Hint = incompleteBroadcast
	}
	if s.name == "envoy_publish" && p.Applied == problem.AppliedUnknown {
		p.Hint = uncertainPublish
		if c.choices.DeclineP6a {
			p.Hint = ""
		}
	}
	if c.choices.DeclineP6a {
		return failure(messageText(s.name, a, p))
	}
	return problemResult(p)
}

type problemError struct{ problem.Problem }

func (e problemError) Error() string { return e.Detail }

func success(value any) *mcp.CallToolResult {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return problemResult(problem.Problem{Code: "INVALID_ANSWER", Detail: "The result could not be encoded."})
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: strings.TrimSuffix(out.String(), "\n")}}}
}

func failure(text string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}, IsError: true}
}

func problemResult(p problem.Problem) *mcp.CallToolResult {
	var out bytes.Buffer
	_ = problem.Write(&out, false, p)
	return failure(strings.TrimSuffix(out.String(), "\n"))
}

func message(a arguments, key string) envoyops.Message {
	return envoyops.Message{
		Text: a.text("message"), IdempotencyKey: key, InReplyTo: a.optional("in_reply_to"), Supersedes: a.optional("supersedes"),
		Urgency: a.optional("urgency"), ExpectsReply: a.raw("expects_reply"), ExpiresAt: a.integer("expires_at"),
	}
}

var (
	sendKey  = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	grantKey = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

func checkSend(a arguments) []string {
	key := a.text("idempotency_key")
	if a.has("idempotency_key") && !sendKey.MatchString(key) && !grantKey.MatchString(key) {
		value, _ := json.Marshal(key)
		return []string{"idempotency_key must be a key Envoy recognises as a repeat: a lower-case UUID, or 32 lower-case hexadecimal digits (the form of a Go harness reply grant's key); got " + string(value)}
	}
	return nil
}

func checkTopics(a arguments) []string {
	if a.has("topics") && len(a.texts("topics")) == 0 {
		return []string{"topics must name at least one topic"}
	}
	return nil
}

func checkUnsubscribe(a arguments) []string {
	if a.has("topics") && len(a.texts("topics")) == 0 {
		return []string{"topics must name at least one topic; omit topics to remove every topic you can remove"}
	}
	return nil
}

func checkBroadcast(a arguments) []string {
	var problems []string
	if a.text("machine") != "" && a.flag("all_machines") {
		problems = append(problems, "choose machine or all_machines, not both")
	}
	if !a.flag("dry_run") && strings.TrimSpace(a.text("message")) == "" {
		problems = append(problems, "message is required unless dry_run is true")
	}
	if a.has("invocation_id") {
		if _, err := uuid.Parse(a.text("invocation_id")); err != nil {
			value, _ := json.Marshal(a.text("invocation_id"))
			problems = append(problems, "invocation_id must be a UUID; got "+string(value))
		}
	}
	return problems
}

func callSubscribe(ctx context.Context, c *caller, a arguments) (any, error) {
	if len(a.texts("topics")) == 0 {
		self, err := c.ops.ViewSelf(ctx)
		if err != nil {
			return nil, err
		}
		return rowOf(self.Socket), nil
	}
	result, err := c.ops.Follow(ctx, a.texts("topics"))
	if err != nil {
		return nil, err
	}
	answer := result.Answer
	if answer.RegistrationError != "" {
		return registrationFailed{Added: list(answer.Added), RegistrationError: answer.RegistrationError}, nil
	}
	refused := func(topic string) bool {
		return slices.ContainsFunc(answer.Refused, func(r agentsocket.TopicRefusal) bool { return r.Topic == topic })
	}
	row := rowOf(result.Session, answer.Added...)
	row.Topics = slices.DeleteFunc(row.Topics, refused)
	out := subscribed{interestRow: row, Warnings: answer.Warnings, Refused: answer.Refused}
	if c.choices.DeclineP1 {
		out.Refused = nil
	}
	return out, nil
}

func callUnsubscribe(ctx context.Context, c *caller, a arguments) (any, error) {
	if a.has("topics") && len(a.texts("topics")) == 0 {
		return unsubscribed{Removed: []string{}, Kept: []string{}}, nil
	}
	result, err := c.ops.Unfollow(ctx, envoyops.UnfollowInput{Topics: a.texts("topics"), All: !a.has("topics")})
	if err != nil {
		return nil, err
	}
	out := unsubscribed{Removed: list(result.Answer.Removed), Kept: list(result.Answer.Kept), RegistrationError: result.Answer.RegistrationError}
	if c.choices.DeclineP10 {
		out.Kept = []string{}
	}
	return out, nil
}

func callList(ctx context.Context, c *caller, _ arguments) (any, error) {
	self, err := c.ops.ViewSelf(ctx)
	if err != nil {
		return nil, err
	}
	out := listed{interestRow: rowOf(self.Socket), Interests: []agentsocket.Topic{}}
	if self.Socket != nil {
		out.Interests = list(self.Socket.Topics)
		if !c.choices.DeclineP2 {
			out.Refused = self.Socket.Refused
			out.RegistrationError = self.Socket.RegistrationError
		}
	}
	return out, nil
}

func callInbox(ctx context.Context, c *caller, _ arguments) (any, error) {
	answer, err := c.ops.Inbox(ctx, 50)
	if err != nil {
		return nil, err
	}
	if c.choices.DeclineP3 {
		out := make([]todaysDelivery, 0, len(answer.Messages))
		for _, m := range answer.Messages {
			out = append(out, todaysDelivery{EventID: m.ID, At: m.At, From: strings.TrimPrefix(m.From, "agent:"), Summary: m.Text})
		}
		return out, nil
	}
	out := make([]delivery, 0, len(answer.Messages))
	for _, m := range answer.Messages {
		out = append(out, delivery{EventID: m.ID, At: m.At, From: m.From, Summary: m.Text, Topic: m.Topic, State: m.State})
	}
	return out, nil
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
			if c.choices.DeclineP7 {
				return sentOf(result.Value, target), nil
			}
			return keptOf(*refusal.Kept, target), nil
		}
	}
	if err != nil {
		return nil, err
	}
	if result.Value.EventID == "" {
		return nil, noEventID(result.Status)
	}
	return sentOf(result.Value, target), nil
}

func noEventID(status int) error {
	return &listenerclient.Error{Code: "INVALID_ANSWER", Detail: "the listener's answer names no event_id", Status: status, Applied: listenerclient.AppliedAnswerLost}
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
				return nil, noEventID(refusal.Status)
			}
			return publishedOf(result.Value, c.named), nil
		}
	}
	if err != nil {
		return nil, err
	}
	if result.Value.EventID == "" {
		return nil, noEventID(result.Status)
	}
	return publishedOf(result.Value, c.named), nil
}

func callRoleSet(ctx context.Context, c *caller, a arguments) (any, error) {
	result, err := c.ops.ClaimRole(ctx, a.text("role"))
	if err != nil {
		return nil, err
	}
	if c.choices.DeclineP4 {
		return subscribed{interestRow: rowOf(result.Session), Warnings: result.Answer.Warnings}, nil
	}
	return claimed{interestRow: rowOf(result.Session), Role: result.Answer.Role, Released: result.Answer.Released, Warnings: result.Answer.Warnings}, nil
}

func callRoleGet(ctx context.Context, c *caller, a arguments) (any, error) {
	lookup, err := c.ops.ViewRole(ctx, a.text("role"))
	if err != nil {
		return nil, err
	}
	var holder roleHolder
	if err := json.Unmarshal(lookup.Raw, &holder); err != nil {
		return nil, &listenerclient.Error{Code: "INVALID_ANSWER", Detail: "the listener returned an unreadable role answer", Applied: listenerclient.AppliedNo}
	}
	if holder.State == "" {
		holder.State = listenerwire.SessionLive
	}
	if holder.HolderState == "" {
		holder.HolderState = holder.State
	}
	return holder, nil
}

func callWhoami(ctx context.Context, c *caller, _ arguments) (any, error) {
	self, err := c.ops.ViewSelf(ctx)
	if err != nil {
		return nil, err
	}
	out := whoami{SessionID: self.ReplyAddress}
	if c.choices.DeclineP5 {
		out.SessionID = self.Session
	}
	if self.Socket != nil {
		out.MachineID, out.Dir = self.Socket.MachineID, self.Socket.Dir
	}
	return out, nil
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
			Machine: a.text("machine"), Dir: a.text("dir"), Title: a.text("title"), Subagents: a.flag("subagents"), Untitled: a.flag("untitled"),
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

func callSessionGet(ctx context.Context, c *caller, a arguments) (any, error) {
	found, err := c.ops.ViewSession(ctx, a.text("session_id"))
	if err != nil {
		return nil, err
	}
	return found.Raw, nil
}

func (c *caller) configNamed(a arguments) envoyops.Config {
	config := c.config
	if a.has("config") {
		config.SettingsPath = a.text("config")
	}
	return config
}

func callConfigGet(_ context.Context, c *caller, a arguments) (any, error) {
	return envoyops.ViewConfig(c.configNamed(a))
}

func callConfigCheck(_ context.Context, c *caller, a arguments) (any, error) {
	checked, err := envoyops.CheckConfig(c.configNamed(a))
	if err != nil {
		return nil, err
	}
	if !checked.Passed {
		return nil, problemError{problem.Problem{
			Code: "CONFIG_INVALID", Detail: "The settings file " + checked.Path + " did not pass its checks.",
			Applied: problem.AppliedNo, Problems: checked.Reasons,
		}}
	}
	return checked, nil
}
