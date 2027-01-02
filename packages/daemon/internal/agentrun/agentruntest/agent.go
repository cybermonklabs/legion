// Package agentruntest is a scripted agent program for tests. On the wire and on the disk it does
// what Claude Code 2.1.355 did behind @agentclientprotocol/claude-agent-acp 0.120.1. A test says
// what the model does in each turn. A prompt that comes during a turn waits for its end.
package agentruntest

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/legionacp"
)

// Model is the name of the model that each turn reports.
const Model = "claude-scripted-1"

// Agent is the scripted agent. ConfigDir is the directory that Claude Code keeps its conversations
// under. Play is what the model does in the turn of a prompt, and nil answers each prompt with OK.
// Refuse can answer a prompt with an error before the agent takes it, and nil lets it through.
// Steering offers _session/steering, which puts a message into the turn of a prompt that runs, as
// codex-acp 2.18.0 does. Steered can give the outcome of such a message in the agent's place. The message
// is then only in the queue, as with Codex until its next request to the model, and Turn.Write puts it
// into the conversation. Keeps leaves it in that queue when its turn is stopped or fails, and takes
// one during a turn that the agent started itself too, as Oh My Pi does. With Joins, session/load sends each
// message as Oh My Pi does: its texts as one and then its pictures, under a new ID, and in the _meta of each update the ID
// that the client gave it and the time at which it came into the conversation.
// Each message stands there under the ID that the client gave it. Unchanged is an
// adapter as its makers publish it: it takes no such ID, and does not say that it takes one.
// Aside takes the prompts and the steered messages in the agent's place, with their IDs, and answers when it likes: a
// prompt with the reason of its end, a steered message with its outcome. What Claude Code says of them then comes from
// Agent.Raw, and Agent.Write puts them into the conversation.
// The agent takes each message only when the channel that Hang gives is closed. Answer can answer
// a setting, and the question for the list of the conversations, with an error.
// Settings are the values of the settings at the start, by their IDs. A setting then takes each value,
// and is said again as Claude Code says it: a change of effort comes in the answer only, and one of the
// mode with session/set_mode says nothing of the current mode. With InAnswer the settings after a change
// of the mode with session/set_config_option come in the answer only, as when Claude Code answers before it
// reports the mode. Copies offers session/fork, and is called for each prompt to a copy and with an empty
// Prompt before the answer to session/fork. With CopyMeta, that offer and its answer have this _meta, and a copy ends
// with session/close alone, as with Oh My Pi 19. Rewinds offers _session/rewind to a client that asks for cursors, and is called for each one that comes while no turn
// runs. It can give a reason or an error in the agent's place. As with Claude Code the first prompt of the
// conversation has no cursor, a prompt that the turn did not show cannot be taken back, and what was taken
// back stays in the file. With Empty, a turn that
// the agent starts itself begins with an empty result before its first request, as when two jobs ended at once.
// Local are commands that the agent answers itself, as Claude Code 2.1.355 does /context and /usage: with no request to
// the model, a result with num_turns 0, and the text of the answer once more from the adapter. A message that comes into
// such a command runs after it, with a request of its own. The adapter then gives the text of that result once more too,
// since its open prompt is still the command, and it answers that prompt last.
//
// One Agent can serve one run after the other, as a program that starts again does.
type Agent struct {
	ConfigDir string
	Model     string
	Play      func(*Turn) Outcome
	Refuse    func(prompt string) *acp.RequestError
	Aside     func(id string, answer func(string))
	Unchanged bool
	Steering  bool
	Steered   func(message string) (outcome string)
	Unshown   bool
	Keeps     bool
	Joins     bool
	Commands  []string
	Hang      func() <-chan struct{}
	Answer    func() *acp.RequestError
	Settings  map[string]string
	InAnswer  bool
	Copies    func(*Copy)
	CopyMeta  map[string]any
	Rewinds   func(cursor string) (reason string, refusal *acp.RequestError)
	Empty     bool
	Local     []string

	mu       sync.Mutex
	requests []Request
	live     *live
}

// Request is one message that the agent got from its client.
type Request struct {
	Method string
	Params json.RawMessage
}

// Text gives the text blocks of a prompt, joined.
func (r Request) Text() string {
	var prompt acp.PromptRequest
	if json.Unmarshal(r.Params, &prompt) != nil {
		return ""
	}
	return textOf(prompt.Prompt)
}

// Copy is a copy of the conversation that session/fork made, or a subagent's session of one. Settings are
// the values that the answer to session/fork has: those of the conversation, and those that the request
// sets. Meta is the _meta of that answer. Agent.Copies can change both.
type Copy struct {
	ID       string
	Prompt   string
	Settings map[string]string
	Meta     map[string]any

	live *live
}

// Send sends this session/update of the copy.
func (c *Copy) Send(update map[string]any) { c.live.updateOf(c.ID, update) }

// Outcome is how a turn ended. The zero value completes it. Status is the HTTP status of the model's
// API, and Error the answer to the prompt in place of a reason to stop. Silent leaves out Claude
// Code's own result, as when it died. Terminal is Claude Code's own word for how the turn ended. CostUSD is what this turn cost. Then is a turn that the agent
// starts itself right after this one, before it takes another prompt. It has the steered messages that wait, which a
// failed turn without Then drops. Late are messages that came with _session/steering:
// the agent writes them into the conversation after its last request to the model, as Codex does. Subagent says that a subagent
// still runs: Claude Code then does not say that it is idle, nor that it runs when the next turn begins. That turn
// begins with the request alone.
type Outcome struct {
	Stop     acp.StopReason
	Error    *acp.RequestError
	Status   int
	Silent   bool
	Terminal string
	CostUSD  float64
	Late     []string
	Then     func(*Turn) Outcome
	Subagent bool

	unwritten bool
}

// WithoutRow gives the outcome of a turn whose prompt is not in the conversation, as when the disk is full. Else the
// agent writes a prompt that Show did not write before its own result, because that result names the prompt.
func (o Outcome) WithoutRow() Outcome {
	o.unwritten = true
	return o
}

// Overloaded is the outcome of a turn after Claude Code has given up on an overloaded model.
func Overloaded() Outcome {
	return Outcome{Status: 529, Error: &acp.RequestError{
		Code:    -32603,
		Message: "Internal error: API Error: 529 Overloaded",
		Data:    json.RawMessage(`{"errorKind":"server_error"}`),
	}}
}

// Requests gives all messages that the agent got, in all its runs, oldest first.
func (a *Agent) Requests() []Request {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.requests)
}

// Gone is what the adapter answers when it lives on and Claude Code behind it has ended.
func Gone() *acp.RequestError {
	return &acp.RequestError{Code: -32603, Message: "Internal error: The Claude Agent session has ended. Please start a new session."}
}

// Prompts gives the texts of all prompts that the agent got, in all its runs, oldest first.
func (a *Agent) Prompts() []string {
	var texts []string
	for _, request := range a.Requests() {
		if request.Method == acp.AgentMethodSessionPrompt {
			texts = append(texts, request.Text())
		}
	}
	return texts
}

// Work lets the agent start a turn itself, as Claude Code does when a job in the background ends. It
// returns when the turn has ended.
func (a *Agent) Work(play func(*Turn) Outcome) {
	a.mu.Lock()
	served := a.live
	a.mu.Unlock()
	if turn := served.take("task-notification", uuid.NewString(), nil); turn != nil {
		turn.run(play)
	}
}

// Jobs says that these jobs of this type run now, and no other one: local_agent is a subagent, and local_bash a command.
// While a subagent runs, Claude Code 2.1.270 and later says neither that it is idle after a result nor that it runs
// when its next turn begins (claude-agent-acp 0.120.1, dist/v1/acp-agent.js:3558-3560 and 3766-3768), as with
// Outcome.Subagent.
func (a *Agent) Jobs(kind string, ids ...string) {
	var tasks []map[string]any
	for _, id := range ids {
		tasks = append(tasks, map[string]any{"task_id": id, "task_type": kind, "description": "Look"})
	}
	a.Tasks(tasks...)
}

// Tasks is Jobs with each job as Claude Code lists it.
func (a *Agent) Tasks(tasks ...map[string]any) {
	a.mu.Lock()
	served := a.live
	a.mu.Unlock()
	served.mu.Lock()
	served.subagents = 0
	for _, task := range tasks {
		if task["task_type"] == "local_agent" {
			served.subagents++
		}
	}
	served.mu.Unlock()
	served.raw(map[string]any{"type": "system", "subtype": "background_tasks_changed", "tasks": append([]map[string]any{}, tasks...)})
}

// Raw sends these messages of Claude Code itself at once, outside the script of a turn.
func (a *Agent) Raw(messages ...map[string]any) {
	a.mu.Lock()
	served := a.live
	a.mu.Unlock()
	for _, message := range messages {
		served.raw(message)
	}
}

// Write puts a person's message into the conversation under this ID, outside the script of a turn.
func (a *Agent) Write(id, text string) {
	a.mu.Lock()
	served := a.live
	a.mu.Unlock()
	served.store.write(map[string]any{
		"type": "user", "uuid": id, "origin": map[string]any{"kind": "human"},
		"message": map[string]any{"role": "user", "content": written([]acp.ContentBlock{acp.TextBlock(text)})},
	})
}

// ShowAnswer is Turn.ShowAnswer outside the script of a turn.
func (a *Agent) ShowAnswer() {
	a.mu.Lock()
	served := a.live
	a.mu.Unlock()
	served.store.answer()
}

// Send sends this session/update of the conversation at once, outside the script of a turn.
func (a *Agent) Send(update map[string]any) {
	a.mu.Lock()
	served := a.live
	a.mu.Unlock()
	served.update(update)
}

// SendFrom sends this session/update of a subagent, which has a session of its own.
func (a *Agent) SendFrom(subagent string, update map[string]any) {
	a.mu.Lock()
	served := a.live
	a.mu.Unlock()
	served.updateOf(subagent, update)
}

// Notify sends this notification of the program's own at once, outside the script of a turn, as Oh My Pi does for a turn
// that it starts itself and for the list of its background jobs.
func (a *Agent) Notify(method string, params map[string]any) {
	a.mu.Lock()
	served := a.live
	a.mu.Unlock()
	served.send(map[string]any{"method": method, "params": params})
}

// Serve speaks ACP on conn until its input ends, and returns when each turn has ended with it.
func (a *Agent) Serve(conn io.ReadWriter) error {
	ctx, end := context.WithCancel(context.Background())
	served := &live{agent: a, ctx: ctx, out: conn}
	a.mu.Lock()
	a.live = served
	a.mu.Unlock()
	defer served.turns.Wait()
	defer end()

	input := bufio.NewReader(conn)
	for {
		line, err := input.ReadBytes('\n')
		if err != nil {
			if err == io.EOF || err == io.ErrClosedPipe {
				return nil
			}
			return err
		}
		var message struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(line, &message); err != nil {
			return fmt.Errorf("the client sent no JSON: %w", err)
		}
		if message.Method == "" {
			continue
		}
		a.mu.Lock()
		a.requests = append(a.requests, Request{Method: message.Method, Params: message.Params})
		a.mu.Unlock()
		served.handle(message.ID, message.Method, message.Params)
	}
}

type live struct {
	agent *Agent
	ctx   context.Context
	turns sync.WaitGroup

	writing sync.Mutex
	out     io.Writer

	mu          sync.Mutex
	store       store
	total       float64
	compactions bool
	notices     bool
	cursors     bool
	set         map[string]string
	turn        *Turn
	idle        chan struct{}
	busy        bool
	subagents   int
	steered     []steered
}

type steered struct{ id, text string }

func (l *live) name(meta map[string]json.RawMessage) string {
	var id string
	if json.Unmarshal(meta[legionacp.KeyMessageID], &id) != nil || l.agent.Unchanged {
		return uuid.NewString()
	}
	return id
}

func (l *live) named(text string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	i := slices.IndexFunc(l.steered, func(message steered) bool { return message.text == text })
	if i < 0 {
		return uuid.NewString()
	}
	id := l.steered[i].id
	l.steered = slices.Delete(l.steered, i, i+1)
	return id
}

func (l *live) send(message map[string]any) {
	message["jsonrpc"] = "2.0"
	line, err := json.Marshal(message)
	if err != nil {
		panic(err)
	}
	l.writing.Lock()
	defer l.writing.Unlock()
	_, _ = l.out.Write(append(line, '\n'))
}

func (l *live) reply(id json.RawMessage, result any) {
	l.send(map[string]any{"id": id, "result": result})
}

func (l *live) refuse(id json.RawMessage, refusal *acp.RequestError) {
	l.send(map[string]any{"id": id, "error": refusal})
}

func (l *live) update(update map[string]any) { l.updateOf(l.store.conversation, update) }

func (l *live) updateOf(session string, update map[string]any) {
	l.send(map[string]any{"method": acp.ClientMethodSessionUpdate, "params": map[string]any{
		"sessionId": session, "update": update,
	}})
}

func (l *live) raw(message map[string]any) {
	message = maps.Clone(message)
	message["session_id"] = l.store.conversation
	l.send(map[string]any{"method": "_claude/sdkMessage", "params": map[string]any{
		"sessionId": l.store.conversation, "message": message,
	}})
}

func (l *live) options() []any {
	if l.agent.Settings != nil {
		return l.settings()
	}
	if l.agent.Model == "" {
		return nil
	}
	return []any{map[string]any{
		"id": "model", "name": "Model", "type": "select", "currentValue": l.agent.Model,
		"options": []any{map[string]any{"name": l.agent.Model, "value": l.agent.Model}},
	}}
}

func (l *live) settings() []any {
	return optionsOf(l.values())
}

func (l *live) values() map[string]string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.set == nil {
		l.set = maps.Clone(l.agent.Settings)
	}
	return maps.Clone(l.set)
}

func optionsOf(values map[string]string) []any {
	options := make([]any, 0, len(values))
	for _, id := range slices.Sorted(maps.Keys(values)) {
		options = append(options, map[string]any{
			"id": id, "name": id, "category": id, "type": "select", "currentValue": values[id],
			"options": []any{map[string]any{"name": "Now", "value": values[id]}, map[string]any{"name": "Plan", "value": "plan"}},
		})
	}
	return options
}

func (l *live) change(id json.RawMessage, method string, params json.RawMessage) {
	var asked struct {
		Option string `json:"configId"`
		Value  string `json:"value"`
		Mode   string `json:"modeId"`
	}
	if err := json.Unmarshal(params, &asked); err != nil {
		l.refuse(id, &acp.RequestError{Code: -32602, Message: err.Error()})
		return
	}
	if method == acp.AgentMethodSessionSetMode {
		asked.Option, asked.Value = "mode", asked.Mode
	}
	l.values()
	l.mu.Lock()
	_, known := l.set[asked.Option]
	if known {
		l.set[asked.Option] = asked.Value
	}
	l.mu.Unlock()
	if !known {
		l.refuse(id, &acp.RequestError{Code: -32602, Message: "Invalid params: " + asked.Option})
		return
	}
	options, mode := l.settings(), method == acp.AgentMethodSessionSetConfigOption && asked.Option == "mode"
	if mode {
		l.update(map[string]any{"sessionUpdate": "current_mode_update", "currentModeId": asked.Value})
	}
	if asked.Option != "effort" && !(mode && l.agent.InAnswer) {
		l.update(map[string]any{"sessionUpdate": "config_option_update", "configOptions": options})
	}
	if method == acp.AgentMethodSessionSetMode {
		l.reply(id, map[string]any{})
		return
	}
	l.reply(id, map[string]any{"configOptions": options})
}

func (l *live) offer() {
	if len(l.agent.Commands) == 0 {
		return
	}
	commands := make([]map[string]any, len(l.agent.Commands))
	for i, name := range l.agent.Commands {
		commands[i] = map[string]any{"name": name, "description": "does " + name}
	}
	l.update(map[string]any{"sessionUpdate": "available_commands_update", "availableCommands": commands})
}

func (l *live) handle(id json.RawMessage, method string, params json.RawMessage) {
	var asked struct {
		Session  string                     `json:"sessionId"`
		Prompt   []acp.ContentBlock         `json:"prompt"`
		Meta     map[string]json.RawMessage `json:"_meta"`
		Settings []struct {
			Option string `json:"configId"`
			Value  string `json:"value"`
		} `json:"configOptions"`
		Client struct {
			Session struct {
				Compaction *struct{} `json:"compaction"`
				Cursors    *struct{} `json:"cursors"`
				Notices    *struct{} `json:"notices"`
			} `json:"session"`
		} `json:"clientCapabilities"`
		Cursor string `json:"cursorId"`
	}
	if err := json.Unmarshal(params, &asked); err != nil {
		l.refuse(id, &acp.RequestError{Code: -32602, Message: err.Error()})
		return
	}
	if l.agent.Hang != nil {
		<-l.agent.Hang()
	}
	switch method {
	case acp.AgentMethodInitialize:
		l.mu.Lock()
		l.compactions = asked.Client.Session.Compaction != nil
		l.notices = asked.Client.Session.Notices != nil
		l.cursors = l.agent.Rewinds != nil && asked.Client.Session.Cursors != nil
		l.mu.Unlock()
		initialized := map[string]any{
			"protocolVersion": 1,
			"agentCapabilities": map[string]any{
				"loadSession":         true,
				"promptCapabilities":  map[string]any{"image": true, "embeddedContext": true},
				"sessionCapabilities": map[string]any{"resume": map[string]any{}, "close": map[string]any{}},
			},
			"agentInfo":   map[string]any{"name": "agentruntest", "version": "1"},
			"authMethods": []any{},
		}
		if l.agent.Copies != nil {
			session := initialized["agentCapabilities"].(map[string]any)["sessionCapabilities"].(map[string]any)
			if l.agent.CopyMeta == nil {
				session["fork"], session["delete"] = map[string]any{}, map[string]any{}
			} else {
				session["fork"] = map[string]any{"_meta": l.agent.CopyMeta}
			}
		}
		meta := map[string]any{}
		if !l.agent.Unchanged {
			meta[legionacp.KeyMessageID] = true
		}
		if l.agent.Steering {
			meta[legionacp.SteeringKey] = legionacp.SteeringSupported{Supported: true}
		}
		initialized["_meta"] = meta
		l.reply(id, initialized)
	case acp.AgentMethodSessionNew:
		l.store = store{directory: l.agent.ConfigDir, conversation: uuid.NewString()}
		l.offer()
		l.reply(id, map[string]any{"sessionId": l.store.conversation, "configOptions": l.options()})
	case acp.AgentMethodSessionLoad, acp.AgentMethodSessionResume:
		kept := store{directory: l.agent.ConfigDir, conversation: asked.Session}
		rows, err := kept.rows()
		if err != nil {
			l.refuse(id, &acp.RequestError{Code: -32002, Message: "Resource not found: " + asked.Session})
			return
		}
		l.store = kept
		l.total = 0
		l.offer()
		for _, row := range rows {
			if row.Type == "cost-state" {
				l.total = row.Cost
			}
			if method == acp.AgentMethodSessionLoad {
				l.replay(row)
			}
		}
		l.reply(id, map[string]any{"configOptions": l.options()})
	case acp.AgentMethodSessionSetConfigOption, acp.AgentMethodSessionList:
		if answer := l.agent.Answer; answer != nil {
			if refusal := answer(); refusal != nil {
				l.refuse(id, refusal)
				return
			}
		}
		if method == acp.AgentMethodSessionList {
			l.reply(id, map[string]any{"sessions": []any{}})
			return
		}
		if l.agent.Settings != nil {
			l.change(id, method, params)
			return
		}
		if options := l.options(); options != nil {
			l.update(map[string]any{"sessionUpdate": "config_option_update", "configOptions": options})
		}
		l.reply(id, map[string]any{"configOptions": []any{}})
	case acp.AgentMethodSessionSetMode:
		l.change(id, method, params)
	case acp.AgentMethodSessionFork:
		copied := &Copy{ID: uuid.NewString(), Settings: l.values(), Meta: l.agent.CopyMeta, live: l}
		for _, first := range asked.Settings {
			copied.Settings[first.Option] = first.Value
		}
		l.agent.Copies(copied)
		answer := map[string]any{"sessionId": copied.ID, "configOptions": optionsOf(copied.Settings)}
		if copied.Meta != nil {
			answer["_meta"] = copied.Meta
		}
		if mode, set := copied.Settings["mode"]; set {
			answer["modes"] = map[string]any{"currentModeId": mode, "availableModes": []any{
				map[string]any{"id": mode, "name": "Now"}, map[string]any{"id": "plan", "name": "Plan"},
			}}
		}
		l.reply(id, answer)
	case acp.AgentMethodSessionDelete, acp.AgentMethodSessionClose:
		l.reply(id, map[string]any{})
	case acp.AgentMethodSessionPrompt:
		if l.store.conversation != asked.Session {
			l.turns.Go(func() {
				l.agent.Copies(&Copy{ID: asked.Session, Prompt: textOf(asked.Prompt), live: l})
				l.reply(id, map[string]any{"stopReason": acp.StopReasonEndTurn})
			})
			return
		}
		if refuse := l.agent.Refuse; refuse != nil {
			if refusal := refuse(textOf(asked.Prompt)); refusal != nil {
				l.refuse(id, refusal)
				return
			}
		}
		if l.agent.Aside != nil {
			l.agent.Aside(l.name(asked.Meta), func(reason string) { l.reply(id, map[string]any{"stopReason": reason}) })
			return
		}
		turn := l.begin("human", l.name(asked.Meta), asked.Prompt)
		l.turns.Go(func() {
			if turn == nil {
				turn = l.take("human", l.name(asked.Meta), asked.Prompt)
			}
			if turn == nil {
				return
			}
			turn.answer = id
			play := l.agent.Play
			if play == nil {
				play = func(turn *Turn) Outcome { return turn.Reply("OK") }
			}
			turn.run(play)
		})
	case acp.AgentMethodSessionCancel:
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.turn != nil {
			l.turn.cancel()
		}
	case legionacp.MethodSteering:
		if l.agent.Aside != nil {
			l.agent.Aside(l.name(asked.Meta), func(outcome string) { l.reply(id, legionacp.SteeringResult{Outcome: outcome}) })
			return
		}
		if !l.agent.Steering {
			l.refuse(id, &acp.RequestError{Code: -32601, Message: "Method not found: " + method})
			return
		}
		if l.agent.Steered == nil {
			l.steer(id, l.name(asked.Meta), asked.Prompt)
			return
		}
		l.turns.Go(func() { l.steer(id, l.name(asked.Meta), asked.Prompt) })
	case legionacp.MethodRewind:
		l.rewind(id, asked.Cursor)
	default:
		l.refuse(id, &acp.RequestError{Code: -32601, Message: "Method not found: " + method})
	}
}

func (l *live) rewind(id json.RawMessage, cursor string) {
	busy := func() bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		return l.turn != nil
	}
	if busy() {
		l.reply(id, legionacp.RewindResult{Reason: "busy"})
		return
	}
	reason, refusal := l.agent.Rewinds(cursor)
	if busy() {
		reason = "busy"
	}
	rows, _ := l.store.rows()
	message := strings.TrimPrefix(cursor, "before:")
	switch {
	case refusal != nil:
		l.refuse(id, refusal)
	case reason != "":
		l.reply(id, legionacp.RewindResult{Reason: reason})
	case !slices.ContainsFunc(rows, func(row row) bool { return row.ID == message }):
		l.refuse(id, &acp.RequestError{Code: -32602, Message: "Invalid params: Cursor " + cursor + " is not a rewind position"})
	default:
		l.store.write(map[string]any{"type": "rewound", "from": message})
		l.reply(id, legionacp.RewindResult{Rewound: true})
	}
}

func (l *live) cursor(message string, anchor map[string]any) {
	l.mu.Lock()
	reads := l.cursors
	l.mu.Unlock()
	rows, _ := l.store.rows()
	first := slices.IndexFunc(rows, func(row row) bool { return row.Type == "assistant" || row.ID == message })
	if reads && first >= 0 && rows[first].ID != message {
		l.update(map[string]any{
			"sessionUpdate": "cursor_update", "cursorId": "before:" + message,
			"capabilities": map[string]any{"fork": map[string]any{}, "rewind": map[string]any{}}, "anchor": anchor,
		})
	}
}

func (l *live) sendAgain(message string, at time.Time, blocks ...acp.ContentBlock) (id string) {
	id, params := message, map[string]any{"sessionId": l.store.conversation}
	if l.agent.Joins {
		id, params["_meta"] = uuid.NewString(), map[string]any{legionacp.KeyMessageID: message, legionacp.KeyAt: at.UnixMilli()}
	}
	for _, block := range blocks {
		params["update"] = map[string]any{"sessionUpdate": "user_message_chunk", "messageId": id, "content": block}
		l.send(map[string]any{"method": acp.ClientMethodSessionUpdate, "params": params})
	}
	return id
}

func (l *live) replay(row row) {
	switch {
	case row.Type == "user" && row.Parent != "":
		l.update(map[string]any{
			"sessionUpdate": "user_message_chunk", "content": acp.TextBlock(row.text()),
			"_meta": map[string]any{"claudeCode": map[string]any{"parentToolUseId": row.Parent}},
		})
	case row.Type == "user" && row.Origin.Kind == "human":
		var blocks []acp.ContentBlock
		if l.agent.Joins {
			blocks = row.joined()
		} else {
			for _, text := range row.texts() {
				blocks = append(blocks, acp.TextBlock(text))
			}
		}
		id := l.sendAgain(row.ID, row.At, blocks...)
		l.cursor(row.ID, map[string]any{"type": "user_message", "messageId": id, "position": "before"})
	case row.Attachment.Type == "queued_command":
		l.sendAgain(row.Attachment.ID, row.At, acp.TextBlock(textOf(row.Attachment.Prompt)))
	case row.Type == "user":
		for _, part := range row.parts() {
			if part.Type == "tool_result" {
				l.update(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": part.Call, "status": "completed"})
			}
		}
	case row.Type == "assistant":
		for _, part := range row.parts() {
			switch part.Type {
			case "text":
				l.update(map[string]any{"sessionUpdate": "agent_message_chunk", "messageId": row.ID, "content": acp.TextBlock(part.Text)})
			case "tool_use":
				l.update(map[string]any{"sessionUpdate": "tool_call", "toolCallId": part.ID, "status": "pending", "kind": "execute", "title": part.Input["command"]})
			}
		}
	}
}

func (l *live) steer(id json.RawMessage, message string, prompt []acp.ContentBlock) {
	l.mu.Lock()
	t := l.turn
	l.mu.Unlock()
	if t == nil || t.Prompt == nil && !l.agent.Keeps || t.ctx.Err() != nil {
		l.reply(id, legionacp.SteeringResult{Outcome: legionacp.OutcomePromptRequired})
		return
	}
	l.mu.Lock()
	l.steered = append(l.steered, steered{message, textOf(prompt)})
	if t.local {
		t.queued = append(t.queued, prompt)
		l.mu.Unlock()
		l.reply(id, legionacp.SteeringResult{Outcome: legionacp.OutcomeInjected})
		return
	}
	l.mu.Unlock()
	outcome := legionacp.OutcomeInjected
	if l.agent.Steered != nil {
		outcome = l.agent.Steered(textOf(prompt))
	} else if !l.agent.Unshown {
		l.message(prompt)
	}
	if outcome == legionacp.OutcomePromptRequired {
		l.mu.Lock()
		l.steered = slices.DeleteFunc(l.steered, func(each steered) bool { return each.id == message })
		l.mu.Unlock()
	}
	l.reply(id, legionacp.SteeringResult{Outcome: outcome})
	t.steers <- textOf(prompt)
}

func (l *live) message(blocks []acp.ContentBlock) {
	l.store.write(map[string]any{
		"type": "user", "uuid": l.named(textOf(blocks)), "origin": map[string]any{"kind": "human"},
		"message": map[string]any{"role": "user", "content": written(blocks)},
	})
}

// Write puts a message that the client put into this turn into the conversation, where Agent.Steered
// gave its outcome.
func (t *Turn) Write(message string) { t.live.message([]acp.ContentBlock{acp.TextBlock(message)}) }

func (l *live) take(origin, id string, prompt []acp.ContentBlock) *Turn {
	l.mu.Lock()
	defer l.mu.Unlock()
	for l.turn != nil {
		idle := l.idle
		l.mu.Unlock()
		select {
		case <-idle:
		case <-l.ctx.Done():
		}
		l.mu.Lock()
		if l.ctx.Err() != nil {
			return nil
		}
	}
	return l.open(origin, id, prompt)
}

func (l *live) begin(origin, id string, prompt []acp.ContentBlock) *Turn {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.turn != nil {
		return nil
	}
	return l.open(origin, id, prompt)
}

func (l *live) open(origin, id string, prompt []acp.ContentBlock) *Turn {
	l.idle = make(chan struct{})
	l.turn = l.newTurn(origin, id, prompt)
	return l.turn
}

func (l *live) newTurn(origin, id string, prompt []acp.ContentBlock) *Turn {
	ctx, cancel := context.WithCancel(l.ctx)
	return &Turn{Prompt: prompt, live: l, id: id, origin: origin, ctx: ctx, cancel: cancel, steers: make(chan string, 100),
		local: prompt != nil && slices.Contains(l.agent.Local, commandOf(textOf(prompt)))}
}

// commandOf gives the name of the command that a prompt starts with, such as context for /context, or "".
func commandOf(text string) string {
	fields := strings.Fields(text)
	if len(fields) == 0 || !strings.HasPrefix(fields[0], "/") {
		return ""
	}
	return strings.TrimPrefix(fields[0], "/")
}

func (t *Turn) run(play func(*Turn) Outcome) {
	if t.local {
		t.runLocal()
		return
	}
	for play != nil {
		if !t.live.busy {
			t.live.raw(map[string]any{"type": "system", "subtype": "session_state_changed", "state": "running"})
		}
		if t.Prompt != nil {
			t.live.raw(map[string]any{"type": "command_lifecycle", "command_uuid": t.id, "state": "queued"})
			t.live.raw(map[string]any{"type": "command_lifecycle", "command_uuid": t.id, "state": "started"})
			t.live.cursor(t.id, map[string]any{"type": "agent_message", "messageId": "the one before", "position": "after"})
		}
		if t.Prompt == nil && t.live.agent.Empty {
			t.live.raw(map[string]any{
				"type": "result", "subtype": "success", "num_turns": 0, "total_cost_usd": t.live.total, "origin": map[string]any{"kind": t.origin},
			})
		}
		t.Request()
		outcome := play(t)
		if t.live.ctx.Err() != nil {
			return
		}
		t.end(outcome)
		t, play = t.live.next(outcome.Then != nil), outcome.Then
	}
}

const localTime = 500 * time.Millisecond

func (t *Turn) runLocal() {
	l := t.live
	defer t.cancel()
	if !l.busy {
		l.raw(map[string]any{"type": "system", "subtype": "session_state_changed", "state": "running"})
	}
	l.raw(map[string]any{"type": "command_lifecycle", "command_uuid": t.id, "state": "queued"})
	l.raw(map[string]any{"type": "command_lifecycle", "command_uuid": t.id, "state": "started"})
	select {
	case <-time.After(localTime):
	case <-t.ctx.Done():
		if l.ctx.Err() != nil {
			return
		}
		l.reply(t.answer, map[string]any{"stopReason": acp.StopReasonCancelled})
		l.raw(map[string]any{"type": "command_lifecycle", "command_uuid": t.id, "state": "cancelled", "idle": true})
		l.raw(map[string]any{"type": "system", "subtype": "session_state_changed", "state": "idle"})
		l.next(false)
		return
	}
	answer := "The usage of " + t.Text() + "."
	t.Show()
	l.raw(map[string]any{
		"type": "result", "subtype": "success", "is_error": false, "num_turns": 0, "duration_api_ms": 0, "total_cost_usd": l.total,
		"origin": map[string]any{"kind": "human"}, "result": answer, "uuid": uuid.NewString(),
	})
	l.update(map[string]any{"sessionUpdate": "agent_message_chunk", "content": acp.TextBlock(answer)})
	l.raw(map[string]any{"type": "command_lifecycle", "command_uuid": t.id, "state": "completed"})
	for {
		l.mu.Lock()
		if len(t.queued) == 0 {
			t.local = false
			l.mu.Unlock()
			break
		}
		prompt := t.queued[0]
		t.queued = t.queued[1:]
		id := uuid.NewString()
		if i := slices.IndexFunc(l.steered, func(message steered) bool { return message.text == textOf(prompt) }); i >= 0 {
			id = l.steered[i].id
		}
		l.mu.Unlock()
		l.raw(map[string]any{"type": "command_lifecycle", "command_uuid": id, "state": "started"})
		l.raw(map[string]any{"type": "system", "subtype": "status", "status": "requesting", "user_message_uuids": []string{id}})
		l.message(prompt)
		said := uuid.NewString()
		l.store.write(map[string]any{
			"type": "assistant", "uuid": said,
			"message": map[string]any{"role": "assistant", "model": Model, "content": []any{map[string]any{"type": "text", "text": "OK"}}},
		})
		l.update(map[string]any{"sessionUpdate": "agent_message_chunk", "messageId": said, "content": acp.TextBlock("OK")})
		l.raw(map[string]any{
			"type": "result", "subtype": "success", "terminal_reason": "completed", "is_error": false, "num_turns": 1, "total_cost_usd": l.total,
			"stop_reason": "end_turn", "origin": map[string]any{"kind": "human"}, "user_message_uuids": []string{id},
		})
		l.update(map[string]any{"sessionUpdate": "agent_message_chunk", "content": acp.TextBlock("OK")})
		l.raw(map[string]any{"type": "command_lifecycle", "command_uuid": id, "state": "completed"})
	}
	l.reply(t.answer, map[string]any{"stopReason": acp.StopReasonEndTurn})
	l.raw(map[string]any{"type": "system", "subtype": "session_state_changed", "state": "idle"})
	l.next(false)
}

// Request says that the agent asks the model now. In the turn of a prompt it names the prompt.
func (t *Turn) Request() {
	message := map[string]any{"type": "system", "subtype": "status", "status": "requesting"}
	if t.Prompt != nil {
		message["user_message_uuids"] = []string{t.id}
	}
	t.live.raw(message)
}

func (l *live) next(own bool) *Turn {
	l.mu.Lock()
	defer l.mu.Unlock()
	if own {
		l.turn = l.newTurn("task-notification", uuid.NewString(), nil)
	} else {
		l.turn = nil
		close(l.idle)
	}
	return l.turn
}

// Turn is one turn of the agent. Prompt is empty for a turn that the agent started itself.
type Turn struct {
	Prompt []acp.ContentBlock

	live   *live
	id     string
	origin string
	answer json.RawMessage
	ctx    context.Context
	cancel context.CancelFunc
	steers chan string
	shown  bool
	local  bool
	queued [][]acp.ContentBlock
}

// ShowSteered writes a message that came with _session/steering into the conversation, as Claude Code
// does when the model reads it. Several messages that it reads together are one row, which has the ID of the last one.
func (t *Turn) ShowSteered(text string, more ...string) {
	id := t.live.named(text)
	if len(more) > 0 {
		ids, blocks := []string{id}, []acp.ContentBlock{acp.TextBlock(text)}
		for _, message := range more {
			blocks[len(blocks)-1].Text.Text += "\n"
			ids, blocks = append(ids, t.live.named(message)), append(blocks, acp.TextBlock(message))
		}
		t.live.store.write(map[string]any{
			"type": "user", "uuid": ids[len(more)], "mergedSendUuids": ids[:len(more)], "origin": map[string]any{"kind": "human"},
			"message": map[string]any{"role": "user", "content": written(blocks)},
		})
		return
	}
	t.live.store.write(map[string]any{
		"type": "attachment", "uuid": uuid.NewString(),
		"attachment": map[string]any{
			"type": "queued_command", "source_uuid": id, "origin": map[string]any{"kind": "human"},
			"prompt": written([]acp.ContentBlock{acp.TextBlock(text)}),
		},
	})
}

// Forget drops the oldest message with this text that came with _session/steering, so the agent never writes it.
func (t *Turn) Forget(text string) { t.live.named(text) }

// Lose makes the program forget a message that the client put into this turn, as when the turn fails before it wrote
// what waits.
func (t *Turn) Lose(message string) { t.live.named(message) }

// Steers gives the text of each message that the client put into this turn with _session/steering.
func (t *Turn) Steers() <-chan string { return t.steers }

// Text gives the text blocks of the prompt, joined.
func (t *Turn) Text() string { return textOf(t.Prompt) }

// Show writes the prompt into the conversation, as Claude Code does before it asks the model.
func (t *Turn) Show() {
	t.shown = true
	t.live.store.write(map[string]any{
		"type": "user", "uuid": t.id, "origin": map[string]any{"kind": "human"},
		"message": map[string]any{"role": "user", "content": written(t.Prompt)},
	})
}

// Say sends a piece of the model's answer, and writes it into the conversation.
func (t *Turn) Say(text string) {
	id := uuid.NewString()
	t.live.store.write(map[string]any{
		"type": "assistant", "uuid": id,
		"message": map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": text}}},
	})
	t.live.update(map[string]any{"sessionUpdate": "agent_message_chunk", "messageId": id, "content": acp.TextBlock(text)})
}

// Call starts a tool call with this command, and gives its ID.
func (t *Turn) Call(command string) string {
	id := callID()
	t.live.store.write(map[string]any{
		"type": "assistant", "uuid": uuid.NewString(),
		"message": map[string]any{"role": "assistant", "content": []any{map[string]any{
			"type": "tool_use", "id": id, "name": "Bash", "input": map[string]any{"command": command},
		}}},
	})
	t.announce(id, command)
	return id
}

// Announce starts a tool call with this command and tells the client of it, as Call does, but writes
// nothing into the conversation: so it is when Claude Code ends before it has written the call. It
// gives the ID of the call.
func (t *Turn) Announce(command string) string {
	id := callID()
	t.announce(id, command)
	return id
}

// Use starts a call of this tool with this input. Like the adapter of Claude Code, it first tells the client
// the name of the tool with an empty input, and then the input.
func (t *Turn) Use(tool, title string, input map[string]any) string {
	id := callID()
	meta := map[string]any{"claudeCode": map[string]any{"toolName": tool}}
	t.live.update(map[string]any{"sessionUpdate": "tool_call", "toolCallId": id, "status": "pending", "kind": "other", "title": tool, "rawInput": map[string]any{}, "_meta": meta})
	t.live.update(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": id, "title": title, "rawInput": input, "_meta": meta})
	return id
}

// Delegate starts a subagent with the tool Agent, which waits for it, and gives the ID of the call. The adapter does not
// show such a call to a client that has subagents, so only Claude Code's own message of the subagent's task tells of it.
// More changes that message.
func (t *Turn) Delegate(description string, more map[string]any) string {
	id := callID()
	t.Begin(id, description, more)
	return id
}

// Begin says that the task of a subagent began, for which the call with this ID waits. More changes that message.
func (t *Turn) Begin(call, description string, more map[string]any) {
	message := map[string]any{
		"type": "system", "subtype": "task_started", "task_id": taskOf(call), "tool_use_id": call, "task_type": "local_agent",
		"subagent_type": "general-purpose", "description": description, "is_backgrounded": false, "spawn_depth": 1, "prompt": "Look.",
	}
	maps.Copy(message, more)
	t.live.raw(message)
}

// Change says what changed in the task of Begin: its status, or that it went to the background.
func (t *Turn) Change(call string, patch map[string]any) {
	t.live.raw(map[string]any{"type": "system", "subtype": "task_updated", "task_id": taskOf(call), "patch": patch})
}

// Return says that the task of Begin ended with this status.
func (t *Turn) Return(call, status string) {
	t.live.raw(map[string]any{
		"type": "system", "subtype": "task_notification", "task_id": taskOf(call), "tool_use_id": call, "status": status,
		"output_file": "", "summary": "It looked.",
	})
}

func taskOf(call string) string { return "a" + strings.TrimPrefix(call, "toolu_") }

func callID() string { return "toolu_" + strings.ReplaceAll(uuid.NewString(), "-", "") }

func (t *Turn) announce(id, command string) {
	t.live.update(map[string]any{"sessionUpdate": "tool_call", "toolCallId": id, "status": "pending", "kind": "execute", "title": "Terminal"})
	t.live.update(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": id, "title": command})
}

// Answer ends a tool call.
func (t *Turn) Answer(call string) {
	t.live.store.write(map[string]any{
		"type": "user", "uuid": uuid.NewString(),
		"message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": call, "content": "done"}}},
	})
	t.Close(call)
}

// Close tells the client that a tool call has its answer, as Answer does, but writes nothing into the
// conversation: so it is when Claude Code ends before it has written the answer.
func (t *Turn) Close(call string) {
	t.live.update(map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": call, "status": "completed"})
}

// Instruct writes the prompt of a subagent that this tool call started into the conversation.
func (t *Turn) Instruct(call, text string) {
	t.live.store.write(map[string]any{
		"type": "user", "uuid": uuid.NewString(), "isSidechain": true, "parent_tool_use_id": call,
		"message": map[string]any{"role": "user", "content": written([]acp.ContentBlock{acp.TextBlock(text)})},
	})
}

// Compaction says that the compaction of the conversation, which this turn is for, has this status.
// Like the real programs, it says so only to a client that reads compactions.
func (t *Turn) Compaction(status string) {
	t.live.mu.Lock()
	reads := t.live.compactions
	t.live.mu.Unlock()
	if !reads {
		return
	}
	update := map[string]any{"sessionUpdate": "compaction_update", "compactionId": t.id, "status": status}
	if status == "failed" {
		update["error"] = "the summary failed"
	}
	t.live.update(update)
}

// Warn gives a warning of the program itself, which the conversation does not keep. Like the real adapters, it
// writes the warning as words of the agent for a client that reads no notices.
func (t *Turn) Warn(title string) {
	t.live.mu.Lock()
	reads := t.live.notices
	t.live.mu.Unlock()
	if !reads {
		t.live.update(map[string]any{"sessionUpdate": "agent_message_chunk", "content": acp.TextBlock("Warning: " + title + "\n\n")})
		return
	}
	t.live.update(map[string]any{"sessionUpdate": "notice", "severity": "warning", "title": title})
}

// Reply shows the prompt, says text and completes the turn.
func (t *Turn) Reply(text string) Outcome {
	if t.Prompt != nil {
		t.Show()
	}
	t.Say(text)
	return Outcome{}
}

// Done ends when the client cancels the turn, and with the connection.
func (t *Turn) Done() <-chan struct{} { return t.ctx.Done() }

// Until waits for ready, or for the end of Done where that comes first.
func (t *Turn) Until(ready <-chan struct{}) {
	select {
	case <-ready:
	case <-t.ctx.Done():
	}
}

// Hold works until the client cancels the turn or the connection ends.
func (t *Turn) Hold() Outcome {
	<-t.ctx.Done()
	return Outcome{Stop: acp.StopReasonCancelled}
}

// Dismiss answers the prompt as cancelled while the turn still works. So does the adapter when a stop
// comes before Claude Code has shown the prompt. The result of the turn follows with its outcome.
func (t *Turn) Dismiss() {
	t.live.reply(t.answer, map[string]any{"stopReason": acp.StopReasonCancelled})
	t.answer = nil
}

// ShowAnswer writes the row of an answer of the model: it has read each message before it.
func (t *Turn) ShowAnswer() { t.live.store.answer() }

func (t *Turn) end(outcome Outcome) {
	defer t.cancel()
	l := t.live
	l.total += outcome.CostUSD
	if outcome.Status != 0 {
		l.raw(map[string]any{"type": "system", "subtype": "api_retry", "attempt": 1, "max_retries": 10, "error_status": outcome.Status})
	}
	if !outcome.Silent {
		if t.Prompt != nil && !outcome.unwritten && !t.shown {
			t.Show()
		}
		l.update(map[string]any{"sessionUpdate": "usage_update", "used": 1, "size": 2, "_meta": map[string]any{"_claude/model": Model}})
		result := map[string]any{
			"type": "result", "subtype": "success", "is_error": outcome.Error != nil, "total_cost_usd": l.total,
			"origin": map[string]any{"kind": t.origin},
		}
		if t.Prompt != nil {
			result["user_message_uuids"] = []string{t.id}
		}
		if outcome.Status != 0 {
			result["api_error_status"] = outcome.Status
		}
		if outcome.Stop == acp.StopReasonRefusal {
			result["stop_reason"] = outcome.Stop
		}
		if outcome.Terminal != "" {
			result["terminal_reason"] = outcome.Terminal
		}
		l.raw(result)
		l.store.write(map[string]any{"type": "cost-state", "totalCostUSD": l.total})
	}
	switch {
	case outcome.Stop == acp.StopReasonCancelled:
		l.store.write(map[string]any{
			"type": "user", "uuid": uuid.NewString(), "interruptedByCancel": true,
			"message": map[string]any{"role": "user", "content": written([]acp.ContentBlock{acp.TextBlock("[Request interrupted by user]")})},
		})
	case outcome.Error != nil, outcome.Stop == acp.StopReasonRefusal:
		l.store.write(map[string]any{
			"type": "assistant", "uuid": uuid.NewString(), "isApiErrorMessage": true,
			"message": map[string]any{"role": "assistant", "model": "<synthetic>", "content": []any{}},
		})
	case !strings.HasPrefix(textOf(t.Prompt), "/"):
		t.ShowAnswer()
	}
	for _, text := range outcome.Late {
		t.ShowSteered(text)
	}
	if !l.agent.Keeps && (outcome.Stop == acp.StopReasonCancelled || outcome.Error != nil && outcome.Then == nil) {
		l.mu.Lock()
		l.steered = nil
		l.mu.Unlock()
	}

	switch {
	case t.answer == nil:
	case outcome.Error != nil:
		l.refuse(t.answer, outcome.Error)
	case outcome.Stop != "":
		l.reply(t.answer, map[string]any{"stopReason": outcome.Stop})
	default:
		l.reply(t.answer, map[string]any{"stopReason": acp.StopReasonEndTurn})
	}
	l.mu.Lock()
	l.busy = outcome.Subagent || l.subagents > 0
	l.mu.Unlock()
	if !l.busy {
		l.raw(map[string]any{"type": "system", "subtype": "session_state_changed", "state": "idle"})
	}
}

func textOf(blocks []acp.ContentBlock) string {
	var texts []string
	for _, block := range blocks {
		if block.Text != nil {
			texts = append(texts, block.Text.Text)
		}
	}
	return strings.Join(texts, "\n")
}
