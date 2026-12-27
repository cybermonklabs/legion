package claudeacp

import (
	"encoding/json"
	"errors"
	"regexp"
	"strings"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// The _meta keys Claude Code's adapter reads and writes. A client sends its options under
// KeyOptions on session/new and session/resume, and the adapter marks a turn it started itself
// under KeyOrigin on that turn's last update.
const (
	KeyClaudeCode = "claudeCode"
	KeyOrigin     = "_claude/origin"
	// OriginTaskNotification is KeyOrigin's kind on the usage_update that ends a turn Claude Code
	// started by itself, after a background command finished (claude-agent-acp 0.120.1, measured
	// 2026-12-27).
	OriginTaskNotification = "task-notification"
)

// MethodRawSDKMessage is the extension notification that carries Claude Code's own messages,
// which the adapter sends only with Options.EmitRawSDKMessages. Legion needs three of them: the
// HTTP status of a model error (system/api_retry and the turn's result), the start of a turn
// Claude Code began by itself, and the proof that it took a steer.
const MethodRawSDKMessage = "_claude/sdkMessage"

// Options are what a session/new or session/resume carries in _meta.claudeCode.options. Each
// field is one Legion needs and Claude Code's own default does not give.
type Options struct {
	// PermissionPrompts "none" denies a tool at once rather than asking, because no person is
	// present. In bypassPermissions nothing asks at all; this covers every other mode.
	PermissionPrompts string `json:"permissionPrompts,omitempty"`
	// IdleCompaction false stops the adapter compacting a session that has been idle for about
	// an hour. Legion decides when a conversation is compacted.
	IdleCompaction *bool `json:"idleCompaction,omitempty"`
	// Plugins are Legion's plugin directories, which carry its tools, skills and hooks.
	Plugins []Plugin `json:"plugins,omitempty"`
}

// Plugin is one entry of Options.Plugins.
type Plugin struct {
	Type string `json:"type"`
	Path string `json:"path"`
}

// LocalPlugin is a plugin Legion ships in the worker's image.
func LocalPlugin(path string) Plugin { return Plugin{Type: "local", Path: path} }

// SessionMeta is the whole _meta.claudeCode of a session/new or session/resume. RawMessages is
// beside Options, not in it: the adapter reads it at _meta.claudeCode.emitRawSDKMessages
// (src/v1/acp-agent.ts, `sessionMeta?.claudeCode?.emitRawSDKMessages ?? false`), and an
// emitRawSDKMessages inside options would be passed to the agent and never read.
type SessionMeta struct {
	Options     Options `json:"options"`
	RawMessages bool    `json:"emitRawSDKMessages,omitempty"`
}

// Meta is the _meta a session/new or session/resume carries.
func (m SessionMeta) Meta() (map[string]any, error) {
	body, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	var claudeCode map[string]any
	if err := json.Unmarshal(body, &claudeCode); err != nil {
		return nil, err
	}
	return map[string]any{KeyClaudeCode: claudeCode}, nil
}

// LegionMeta is what every Legion session sends, with the plugin directories it ships.
func LegionMeta(pluginDirs ...string) SessionMeta {
	off := false
	meta := SessionMeta{
		RawMessages: true,
		Options: Options{
			PermissionPrompts: "none",
			IdleCompaction:    &off,
		},
	}
	for _, dir := range pluginDirs {
		meta.Options.Plugins = append(meta.Options.Plugins, LocalPlugin(dir))
	}
	return meta
}

// httpStatus reads the status out of the text Claude Code puts a model error in. ACP version 1
// carries no number: for a 529 the adapter answers -32603 with data.errorKind "server_error" and
// the number only in the message, and for a 401 it answers -32000 with neither (measured on
// claude-agent-acp 0.120.1 with Claude Code 2.1.327 and 2.1.355, 2026-12-27). A raw api_retry
// message carries error_status, which RawStatus reads and a caller should prefer.
var httpStatus = regexp.MustCompile(`\bAPI Error: (\d{3})\b`)

// TurnError is how a turn that the agent failed is reported to the daemon, or nil where err is
// not the agent's answer. The HTTP status is read from the raw messages where the caller saw one,
// and from the error's text otherwise.
func TurnError(err error, rawStatus int) *shimwire.PromptError {
	if err == nil {
		return nil
	}
	var answer *acp.RequestError
	if !errors.As(err, &answer) {
		return &shimwire.PromptError{Message: err.Error(), Retryable: false}
	}

	outcome := &shimwire.PromptError{
		Message:    answer.Message,
		HTTPStatus: rawStatus,
		Code:       errorKind(answer),
	}
	if outcome.HTTPStatus == 0 {
		if found := httpStatus.FindStringSubmatch(answer.Message); found != nil {
			outcome.HTTPStatus = atoi(found[1])
		}
	}
	if answer.Code == codeAuthRequired && outcome.HTTPStatus == 0 {
		// The adapter answers "Authentication required" with no number for a 401, and the text
		// chunk before it says "Invalid API key". Nothing else uses this code.
		outcome.HTTPStatus = 401
	}
	outcome.Retryable = retryable(outcome.HTTPStatus)
	return outcome
}

// codeAuthRequired is the JSON-RPC code the adapter answers for a model that refused the
// credential. The Go SDK spells the same number in NewAuthRequired.
const codeAuthRequired = -32000

// retryable says whether Legion should try the same turn again. A 401 is the operator's to fix; a
// 529 and the other server errors pass.
func retryable(status int) bool {
	switch {
	case status == 0:
		return false
	case status == 408, status == 409, status == 429:
		return true
	case status >= 500:
		return true
	default:
		return false
	}
}

// errorKind is the adapter's own name for a failure, from the error's data, and empty where it
// sent none. For a 529 it is "server_error".
func errorKind(answer *acp.RequestError) string {
	if len(answer.Data) == 0 {
		return ""
	}
	var data struct {
		ErrorKind string `json:"errorKind"`
	}
	if json.Unmarshal(answer.Data, &data) != nil {
		return ""
	}
	return data.ErrorKind
}

func atoi(digits string) int {
	status := 0
	for _, r := range digits {
		status = status*10 + int(r-'0')
	}
	return status
}

// RawStatus is the HTTP status in one of Claude Code's own messages, and 0 where it carries none.
// Both the retry notice during a turn (type "system", subtype "api_retry") and the turn's own
// result carry it, under error_status and api_error_status (measured 2026-12-27).
func RawStatus(params json.RawMessage) int {
	var message struct {
		Message struct {
			ErrorStatus    int `json:"error_status"`
			APIErrorStatus int `json:"api_error_status"`
		} `json:"message"`
		ErrorStatus    int `json:"error_status"`
		APIErrorStatus int `json:"api_error_status"`
	}
	if json.Unmarshal(params, &message) != nil {
		return 0
	}
	for _, status := range []int{
		message.Message.ErrorStatus, message.Message.APIErrorStatus,
		message.ErrorStatus, message.APIErrorStatus,
	} {
		if status != 0 {
			return status
		}
	}
	return 0
}

// EndsAgentTurn reports whether this update is the end of a turn Claude Code began by itself.
// ACP version 1 reports no such turn, so the adapter's own mark on its last update is the only
// signal: a usage_update whose _meta carries _claude/origin.kind "task-notification". Its text
// arrives before it, as ordinary updates with no prompt open.
func EndsAgentTurn(u acpclient.Update) bool {
	if u.Kind != "usage_update" {
		return false
	}
	var params struct {
		Update struct {
			Meta map[string]json.RawMessage `json:"_meta"`
		} `json:"update"`
		Meta map[string]json.RawMessage `json:"_meta"`
	}
	if json.Unmarshal(u.Raw, &params) != nil {
		return false
	}
	for _, meta := range []map[string]json.RawMessage{params.Update.Meta, params.Meta} {
		raw, ok := meta[KeyOrigin]
		if !ok {
			continue
		}
		var origin struct {
			Kind string `json:"kind"`
		}
		if json.Unmarshal(raw, &origin) == nil && origin.Kind == OriginTaskNotification {
			return true
		}
	}
	return false
}

// Usage is what a turn's model calls cost, as the daemon records it. Claude Code's adapter gives
// tokens on every turn's answer, and the dollars on the usage_update that ends the turn, under
// cost.amount beside a cumulativeUsage of the whole session (measured 2026-12-27).
type Usage struct {
	Input      int64
	Output     int64
	CacheRead  int64
	CacheWrite int64
	Total      int64
	// CostUSD is the session's cost so far, not this turn's: the adapter counts from the
	// session's start. A turn's own cost is the rise since the turn before it.
	CostUSD float64
}

// ReadUsage is the usage of a turn the client prompted, from the agent's own answer. The answer
// carries no cost; ReadUsageUpdate does.
func ReadUsage(answer acp.PromptResponse) Usage {
	if answer.Usage == nil {
		return Usage{}
	}
	return Usage{
		Input:      answer.Usage.InputTokens,
		Output:     answer.Usage.OutputTokens,
		CacheRead:  deref(answer.Usage.CachedReadTokens),
		CacheWrite: deref(answer.Usage.CachedWriteTokens),
		Total:      answer.Usage.TotalTokens,
	}
}

// ReadUsageUpdate is the session's usage and cost out of a usage_update, and false where that
// update carries neither. Only the update that ends a turn carries them; the ones during a turn
// carry the context size alone.
func ReadUsageUpdate(u acpclient.Update) (Usage, bool) {
	if u.Kind != "usage_update" {
		return Usage{}, false
	}
	var params struct {
		Update struct {
			Cost *struct {
				Amount   float64 `json:"amount"`
				Currency string  `json:"currency"`
			} `json:"cost"`
			Cumulative *struct {
				TotalTokens       int64 `json:"totalTokens"`
				InputTokens       int64 `json:"inputTokens"`
				OutputTokens      int64 `json:"outputTokens"`
				CachedReadTokens  int64 `json:"cachedReadTokens"`
				CachedWriteTokens int64 `json:"cachedWriteTokens"`
			} `json:"cumulativeUsage"`
		} `json:"update"`
	}
	if json.Unmarshal(u.Raw, &params) != nil || params.Update.Cumulative == nil {
		return Usage{}, false
	}
	usage := Usage{
		Input:      params.Update.Cumulative.InputTokens,
		Output:     params.Update.Cumulative.OutputTokens,
		CacheRead:  params.Update.Cumulative.CachedReadTokens,
		CacheWrite: params.Update.Cumulative.CachedWriteTokens,
		Total:      params.Update.Cumulative.TotalTokens,
	}
	if cost := params.Update.Cost; cost != nil && cost.Currency == "USD" {
		usage.CostUSD = cost.Amount
	}
	return usage, true
}

func deref(value *int64) int64 {
	if value == nil {
		return 0
	}
	return *value
}

// TookSteer reports whether params, those of a MethodRawSDKMessage, show Claude Code taking the
// text of a steer into the running turn. The adapter answers a steer "injected" as soon as it is
// queued, which is no proof that the model got it. The echo of the text as a user message is. The
// caller matches it by the text, because "injected" carries no identifier. A tool's result is a
// user message too, so only text blocks count.
func TookSteer(params json.RawMessage, text string) bool {
	if strings.TrimSpace(text) == "" {
		return false
	}
	var raw struct {
		Message struct {
			Type    string `json:"type"`
			Message struct {
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			} `json:"message"`
		} `json:"message"`
	}
	if json.Unmarshal(params, &raw) != nil || raw.Message.Type != "user" {
		return false
	}
	for _, block := range raw.Message.Message.Content {
		if block.Type == "text" && strings.Contains(block.Text, text) {
			return true
		}
	}
	return false
}
