package codexbridge

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const startupTimeout = 90 * time.Second

const maxEarlyEvents = 128

const lifecycleSettlementTimeout = 250 * time.Millisecond

type bridge struct {
	shim           *shimwire.Writer
	native         *json.Encoder
	nativeMessages <-chan wireRead[nativeMessage]
	nextID         int
	threadID       string
	home           string
	updateMarkPath string
	cwd            string
	issueWorkspace string
	wantedCwd      string
	starting       *pendingStart
	active         *activeTurn
	lastTurnID     string
	turnSequence   uint64
	interrupting   *pendingInterrupt
	roleLifecycle  *roleOutput

	envoyHookSource  string
	launchGeneration uint64
}

type pendingStart struct {
	id        int
	prompt    shimwire.Prompt
	cwd       string
	early     []turnEvent
	interrupt string
}

type activeTurn struct {
	id                   string
	promptID             string
	failure              *nativeTurnError
	assistantText        string
	promptText           string
	tools                map[string]nativeTool
	lastToolProgress     time.Time
	reportedToolActivity bool
}

type pendingInterrupt struct {
	id      int
	request string
}

type turnEvent struct {
	method        string
	id            string
	terminal      nativeTurn
	failure       *nativeTurnError
	userText      string
	clientID      string
	assistantText string
	toolID        string
	tool          nativeTool
	toolFailed    bool
	hookDigests   []string
}

type nativeTool struct {
	kind string
	name string
}

func serve(ctx context.Context, cfg Config, in io.Reader, out io.Writer, nativeIn io.Writer, nativeOut io.Reader) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	b := &bridge{shim: shimwire.NewWriter(out), native: json.NewEncoder(nativeIn), nativeMessages: nativeReader(ctx, nativeOut)}
	startup, endStartup := context.WithTimeout(ctx, startupTimeout)
	defer endStartup()
	if err := b.openThread(startup, cfg); err != nil {
		return err
	}
	if cfg.Register != nil {
		if err := cfg.Register(startup, cfg.Env); err != nil {
			return fmt.Errorf("register the Codex role: %w", err)
		}
	}
	endStartup()
	var lifecycleFailed, lifecycleExited <-chan struct{}
	if cfg.Lifecycle != nil {
		role, err := cfg.Lifecycle(ctx, cfg.Env)
		if err != nil {
			return fmt.Errorf("start the Codex role lifecycle: %w", err)
		}
		b.roleLifecycle = startRoleOutput(ctx, role)
		defer b.roleLifecycle.close()
		lifecycleFailed = b.roleLifecycle.ctx.Done()
		lifecycleExited = b.roleLifecycle.exited
	}
	shim := shimReader(ctx, in)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := b.roleLifecycle.err(); err != nil {
			return b.stopAfterLifecycleFailure(ctx, cfg.Warn, err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-lifecycleFailed:
		case <-lifecycleExited:
		case read, ok := <-b.nativeMessages:
			m, err := readNative(read, ok)
			if err != nil {
				return err
			}
			if err := b.fromNative(m); err != nil {
				return err
			}
		case read, ok := <-shim:
			if err := b.roleLifecycle.err(); err != nil {
				return b.stopAfterLifecycleFailure(ctx, cfg.Warn, err)
			}
			if !ok || errors.Is(read.err, io.EOF) {
				if b.active != nil || b.starting != nil {
					return errors.New("worker-shim input ended during a Codex turn")
				}
				return nil
			}
			if read.err != nil {
				return fmt.Errorf("read worker-shim: %w", read.err)
			}
			if read.value.FrameType() == shimwire.TypeShutdown {
				return nil
			}
			if err := b.fromShim(read.value); err != nil {
				return err
			}
		}
	}
}

func (b *bridge) stopAfterLifecycleFailure(ctx context.Context, warn func(string), failure error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if warn != nil {
		warn(failure.Error())
	}
	return errors.Join(failure, b.settlePrompt(ctx))
}

func (b *bridge) settlePrompt(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, lifecycleSettlementTimeout)
	defer cancel()
	if b.starting != nil {
		b.starting.interrupt = ""
		b.starting.early = slices.DeleteFunc(b.starting.early, func(event turnEvent) bool {
			return event.method != "turn/completed" && event.method != "error"
		})
	}
	for ctx.Err() == nil && (b.starting != nil || b.active != nil && b.active.promptID != "") {
		select {
		case <-ctx.Done():
			return nil
		case read, ok := <-b.nativeMessages:
			if !ok || read.err != nil {
				return nil
			}
			m := read.value
			switch {
			case len(m.ID) == 0 && (m.Method == "turn/completed" || m.Method == "error"):
				if err := b.notify(m); err != nil {
					return err
				}
			case m.Method == "" && b.starting != nil:
				if id, ok := rpcID(m); ok && id == b.starting.id {
					if err := b.started(m); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

func (b *bridge) reply(id, command, failure string) error {
	return b.shim.WriteFrame(shimwire.Response{ID: id, Command: command, Success: failure == "", Error: failure})
}

func (b *bridge) fromShim(frame shimwire.Frame) error {
	var id string
	switch f := frame.(type) {
	case shimwire.NegotiateProtocol:
		if f.ProtocolVersion != 2 {
			return b.reply(f.ID, shimwire.TypeNegotiateProtocol, "the Codex bridge supports worker protocol version 2")
		}
		return b.reply(f.ID, shimwire.TypeNegotiateProtocol, "")
	case shimwire.GetState:
		streaming := b.starting != nil || b.active != nil
		data, err := json.Marshal(shimwire.StateData{IsStreaming: &streaming})
		if err != nil {
			return err
		}
		return b.shim.WriteFrame(shimwire.Response{ID: f.ID, Command: shimwire.TypeGetState, Success: true, Data: data})
	case shimwire.Prompt:
		return b.startTurn(f)
	case shimwire.Handoff:
		id = f.ID
	case shimwire.ReadUnpushed:
		id = f.ID
	case shimwire.WorkspaceWork:
		id = f.ID
	case shimwire.AgentSecretsEnrollment:
		id = f.ID
	case shimwire.AgentSecretsToken:
		id = f.ID
	case shimwire.ModelTotals:
		id = f.ID
	case shimwire.Raw:
		var request struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(f.JSON, &request); err != nil || request.ID == "" {
			return nil
		}
		if f.Type == "abort" {
			return b.interruptTurn(request.ID)
		}
		id = request.ID
	}
	if id == "" {
		return nil
	}
	return b.reply(id, frame.FrameType(), "the Codex bridge does not support this worker request")
}

func (b *bridge) startTurn(prompt shimwire.Prompt) error {
	if prompt.ID == "" || prompt.DeliveryID == "" || prompt.Message == "" {
		return b.reply(prompt.ID, shimwire.TypePrompt, "the prompt requires a request ID, delivery ID, and text")
	}
	if b.starting != nil || b.active != nil {
		return b.shim.WriteFrame(shimwire.Response{ID: prompt.ID, Command: shimwire.TypePrompt, Error: "Codex is already running a turn", Code: shimwire.CodeSessionBusy})
	}
	if branch, dir := taskDirectory(prompt.Message); dir != "" {
		canonical, err := workspace.TaskDir(b.issueWorkspace, branch)
		if err != nil || canonical != dir {
			return b.reply(prompt.ID, shimwire.TypePrompt, "the task working copy does not match the issue workspace and branch")
		}
		b.wantedCwd = canonical
	}
	cwd := b.cwd
	if b.wantedCwd != "" {
		info, err := os.Lstat(b.wantedCwd)
		switch {
		case err == nil && info.IsDir():
			cwd = b.wantedCwd
		case errors.Is(err, os.ErrNotExist):
		default:
			return b.reply(prompt.ID, shimwire.TypePrompt, "the task working copy is not an accessible directory")
		}
	}
	// arch: sends id=agent-provider-codex in="Agents (their plugins and worker shim)" to="Model providers" via="Local JSON-RPC to Codex, then HTTP or HTTPS Responses API" crosses="Agent prompts, tool context, and streamed model output" direction="two-way" when="worker_backends names codex, or codex_issues"
	id, err := b.nextRequest("turn/start", map[string]any{
		"threadId": b.threadID, "cwd": cwd,
		"input": []map[string]any{{"type": "text", "text": prompt.Message, "text_elements": []any{}}},
	})
	if err != nil {
		return err
	}
	b.starting = &pendingStart{id: id, prompt: prompt, cwd: cwd}
	return nil
}

func (b *bridge) interruptTurn(request string) error {
	switch {
	case b.interrupting != nil || b.starting != nil && b.starting.interrupt != "":
		return b.reply(request, "abort", "a Codex interrupt is already pending")
	case b.starting != nil:
		b.starting.interrupt = request
		return nil
	case b.active == nil:
		return b.reply(request, "abort", "")
	}
	id, err := b.nextRequest("turn/interrupt", map[string]string{"threadId": b.threadID, "turnId": b.active.id})
	if err != nil {
		return err
	}
	b.interrupting = &pendingInterrupt{id: id, request: request}
	return nil
}

func (b *bridge) fromNative(m nativeMessage) error {
	if m.Method != "" {
		if len(m.ID) != 0 {
			return b.refuseNativeRequest(m)
		}
		return b.notify(m)
	}
	id, ok := rpcID(m)
	if !ok {
		return nil
	}
	switch {
	case b.starting != nil && id == b.starting.id:
		return b.started(m)
	case b.interrupting != nil && id == b.interrupting.id:
		request := b.interrupting.request
		b.interrupting = nil
		if m.Error != nil {
			return b.reply(request, "abort", fmt.Sprintf("Codex turn/interrupt refused with error code %d", m.Error.Code))
		}
		if len(m.Result) == 0 || string(m.Result) == "null" {
			return b.reply(request, "abort", "Codex turn/interrupt returned no result")
		}
		return b.reply(request, "abort", "")
	default:
		return nil
	}
}

func (b *bridge) started(m nativeMessage) error {
	start := b.starting
	b.starting = nil
	if m.Error != nil {
		if err := b.reply(start.prompt.ID, shimwire.TypePrompt, fmt.Sprintf("Codex turn/start refused with error code %d", m.Error.Code)); err != nil {
			return err
		}
		if start.interrupt != "" {
			if err := b.reply(start.interrupt, "abort", "Codex did not accept the turn"); err != nil {
				return err
			}
		}
		for _, event := range start.early {
			if err := b.turnEvent(event); err != nil {
				return err
			}
		}
		return nil
	}
	var result struct {
		Turn nativeTurn `json:"turn"`
	}
	if err := json.Unmarshal(m.Result, &result); err != nil || result.Turn.ID == "" || result.Turn.ID == b.lastTurnID {
		return errors.New("Codex turn/start returned no new native turn ID")
	}
	b.cwd = start.cwd
	if err := b.reply(start.prompt.ID, shimwire.TypePrompt, ""); err != nil {
		return err
	}
	if err := b.begin(result.Turn.ID, start.prompt); err != nil {
		return err
	}
	for _, event := range start.early {
		if event.id == result.Turn.ID {
			if err := b.turnEvent(event); err != nil {
				return err
			}
		}
	}
	if start.interrupt != "" {
		return b.interruptTurn(start.interrupt)
	}
	return nil
}

func (b *bridge) notify(m nativeMessage) error {
	event := turnEvent{method: m.Method}
	switch m.Method {
	case "turn/started", "turn/completed":
		var n turnNotification
		if err := json.Unmarshal(m.Params, &n); err != nil || n.ThreadID != b.threadID || n.Turn.ID == "" {
			return nil
		}
		event.id, event.terminal = n.Turn.ID, n.Turn
	case "error":
		var n nativeErrorNotification
		if err := json.Unmarshal(m.Params, &n); err != nil || n.ThreadID != b.threadID || n.TurnID == "" || n.WillRetry {
			return nil
		}
		event.id, event.failure = n.TurnID, &n.Error
	case "hook/completed":
		if b.roleLifecycle == nil || b.envoyHookSource == "" {
			return nil
		}
		var n nativeHookNotification
		if err := json.Unmarshal(m.Params, &n); err != nil || n.ThreadID != b.threadID || n.TurnID == "" ||
			n.Run.EventName != "postToolUse" || n.Run.HandlerType != "command" || n.Run.ExecutionMode != "sync" ||
			n.Run.Scope != "turn" || n.Run.Source != "plugin" || n.Run.SourcePath != b.envoyHookSource || n.Run.Status != "completed" {
			return nil
		}
		for _, entry := range n.Run.Entries {
			if text := strings.TrimSpace(entry.Text); entry.Kind == "context" && text != "" {
				event.id = n.TurnID
				event.hookDigests = append(event.hookDigests, fmt.Sprintf("%x", sha256.Sum256([]byte(text))))
			}
		}
		if len(event.hookDigests) == 0 {
			return nil
		}
	case "item/started", "item/completed",
		"item/commandExecution/outputDelta", "item/commandExecution/terminalInteraction",
		"item/fileChange/patchUpdated", "item/mcpToolCall/progress":
		var ok bool
		event, ok = b.itemEvent(m.Method, m.Params)
		if !ok {
			return nil
		}
	default:
		return nil
	}
	if b.starting != nil {
		if len(b.starting.early) == maxEarlyEvents {
			return errors.New("too many Codex lifecycle notifications before the turn/start response")
		}
		b.starting.early = append(b.starting.early, event)
		return nil
	}
	return b.turnEvent(event)
}

func (b *bridge) turnEvent(event turnEvent) error {
	if event.id == b.lastTurnID {
		return nil
	}
	if b.active == nil {
		if event.method == "turn/started" {
			return b.begin(event.id, shimwire.Prompt{})
		}
		return nil
	}
	if event.id != b.active.id {
		return nil
	}
	switch event.method {
	case "error":
		b.active.failure = event.failure
	case "hook/completed":
		for _, digest := range event.hookDigests {
			b.lifecycle(roleEvent{Event: "hook-context", TurnID: event.id, Digest: digest})
		}
	case "item/started":
		return b.startTool(event)
	case "item/completed":
		if event.toolID != "" {
			return b.endTool(event)
		}
		if event.userText != "" && (event.clientID != "" || event.userText != b.active.promptText) {
			if err := b.recordRelayConsumption(event.clientID); err != nil {
				return fmt.Errorf("record the consumed Codex relay input: %w", err)
			}
			b.lifecycle(roleEvent{Event: "turn-input", Text: event.userText, ClientID: event.clientID})
		}
		if event.assistantText != "" {
			b.active.assistantText = event.assistantText
		}
	case "turn/completed":
		return b.end(event.terminal)
	default:
		return b.toolProgress(event)
	}
	return nil
}

func (b *bridge) startTool(event turnEvent) error {
	if _, open := b.active.tools[event.toolID]; open {
		return nil
	}
	if b.active.tools == nil {
		b.active.tools = make(map[string]nativeTool)
	}
	b.active.tools[event.toolID] = event.tool
	return b.toolActivity(shimwire.ToolExecutionStart{ToolCallID: event.toolID, ToolName: event.tool.name})
}

func (b *bridge) endTool(event turnEvent) error {
	tool, open := b.active.tools[event.toolID]
	if !open || tool != event.tool {
		return nil
	}
	delete(b.active.tools, event.toolID)
	return b.toolActivity(shimwire.ToolExecutionEnd{ToolCallID: event.toolID, ToolName: tool.name, IsError: event.toolFailed})
}

func (b *bridge) toolProgress(event turnEvent) error {
	tool, open := b.active.tools[event.toolID]
	if !open || tool.kind != event.tool.kind {
		return nil
	}
	now := time.Now()
	if now.Sub(b.active.lastToolProgress) < time.Second {
		return nil
	}
	b.active.lastToolProgress = now
	return b.toolActivity(shimwire.ToolExecutionStart{ToolName: tool.name})
}

func (b *bridge) toolActivity(frame shimwire.Frame) error {
	if err := b.shim.WriteFrame(frame); err != nil {
		return err
	}
	if !b.active.reportedToolActivity {
		b.active.reportedToolActivity = true
		b.lifecycle(roleEvent{Event: "tool-call"})
	}
	return nil
}

func (b *bridge) begin(turnID string, prompt shimwire.Prompt) error {
	b.active = &activeTurn{id: turnID, promptID: prompt.ID, promptText: prompt.Message}
	if err := b.shim.WriteFrame(shimwire.AgentStart{DeliveryID: prompt.DeliveryID}); err != nil {
		return err
	}
	b.lifecycle(roleEvent{Event: "turn-started", Text: prompt.Message})
	return nil
}

func (b *bridge) end(turn nativeTurn) error {
	if turn.Status == "inProgress" {
		return errors.New("Codex reported an in-progress turn as terminal")
	}
	active := b.active
	b.active = nil
	b.lastTurnID = turn.ID
	b.turnSequence++
	if err := b.shim.WriteFrame(shimwire.AgentEnd{}); err != nil {
		return err
	}
	result := shimwire.PromptResult{ID: active.promptID, AgentInvoked: true, TurnSequence: b.turnSequence}
	failure := turn.Error
	if failure == nil {
		failure = active.failure
	}
	refused := turn.Status != "completed" || failure != nil
	provider := providerFailure(failure)
	if active.promptID != "" {
		switch {
		case turn.Status == "interrupted":
			result.Status = "aborted"
		case !refused:
			result.Status = shimwire.PromptStatusCompleted
		default:
			result.Status = "error"
			result.Error = provider
			if result.Error == nil {
				result.Error = &shimwire.PromptError{Message: "Codex reported a failed turn"}
			}
		}
		if err := b.shim.WriteFrame(result); err != nil {
			return err
		}
	}
	event := roleEvent{Event: "turn-ended", TurnID: turn.ID, LastAssistantText: active.assistantText, Refused: refused}
	if active.promptID == "" {
		switch {
		case !refused:
			event.Outcome = &roleTurnOutcome{Sequence: b.turnSequence}
		case provider != nil && (turn.Status == "failed" || turn.Status == "completed"):
			event.Outcome = &roleTurnOutcome{
				Sequence:      b.turnSequence,
				ProviderError: &roleProviderError{Message: provider.Message, HTTPStatus: provider.HTTPStatus, Code: provider.Code},
			}
		}
	}
	b.lifecycle(event)
	return nil
}

func providerFailure(failure *nativeTurnError) *shimwire.PromptError {
	if failure == nil {
		return nil
	}
	result := &shimwire.PromptError{Message: "Codex reported a failed turn"}
	var kind string
	if json.Unmarshal(failure.Info, &kind) == nil {
		switch kind {
		case "cyberPolicy":
			result.Code = "cyber_policy"
			return result
		case "usageLimitExceeded", "rateLimitExceeded", "flexUnavailable", "serverOverloaded", "modelNotFound",
			"policyCapacityUnavailable", "internalServerError", "unauthorized", "badRequest":
			return result
		default:
			return nil
		}
	}
	var detail map[string]json.RawMessage
	if json.Unmarshal(failure.Info, &detail) != nil || len(detail) != 1 {
		return nil
	}
	for kind, body := range detail {
		switch kind {
		case "httpConnectionFailed", "responseStreamConnectionFailed", "responseStreamDisconnected", "responseTooManyFailedAttempts":
			var value *struct {
				HTTPStatus *int `json:"httpStatusCode"`
			}
			if json.Unmarshal(body, &value) != nil || value == nil {
				return nil
			}
			if value.HTTPStatus != nil {
				status := *value.HTTPStatus
				if status < 400 || status >= 600 {
					return nil
				}
				result.HTTPStatus = status
				result.Message = fmt.Sprintf("Codex reported a provider error (HTTP %d)", status)
				result.Retryable = status == 429 || status >= 500
			}
			return result
		}
	}
	return nil
}
