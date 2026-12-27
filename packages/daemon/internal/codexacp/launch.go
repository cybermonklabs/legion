package codexacp

import (
	"context"
	"encoding/json"
	"fmt"

	acp "github.com/coder/acp-go-sdk"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// AdapterEnv is env for the ACP adapter: it runs codex, and it takes its settings from the launch's CODEX_HOME alone.
// A variable that would override that home is dropped.
// The adapter otherwise makes one more model call after each turn, to suggest the next prompt.
func AdapterEnv(env []string, codex string) []string {
	return append(shimwire.WithoutEnv(env,
		"CODEX_PATH", "CODEX_CONFIG", "MODEL_PROVIDER", "DEFAULT_AUTH_REQUEST", "INITIAL_AGENT_MODE", "APP_SERVER_LOGS",
		"CODEX_API_KEY", "OPENAI_API_KEY", "CODEX_ACP_PROMPT_SUGGESTIONS", "CODEX_ACP_EXTERNAL_SANDBOX"),
		"CODEX_PATH="+codex, "CODEX_ACP_PROMPT_SUGGESTIONS=false")
}

// Capabilities is what Legion tells the adapter it can take. The asyncTasks extension reports a background command
// that ends after its turn, which Wakes needs. Child sessions are left out: with them, a prompt's answer waits for
// each child to end.
func Capabilities() acp.ClientCapabilities {
	return acp.ClientCapabilities{
		Meta:    acp.Meta{"jetbrains": json.RawMessage(`{"air":{"version":1,"capabilities":["asyncTasks"]}}`)},
		Session: &acp.ClientSessionCapabilities{Compaction: &acp.CompactionCapabilities{}},
	}
}

// Prompter starts a turn and returns when it ends.
type Prompter interface {
	Prompt(context.Context, acp.PromptRequest) (acp.PromptResponse, error)
}

// Compact compacts the session's conversation and returns when that has ended. Codex's command takes no text, so
// Legion's instructions are the compact_prompt of the launch's configuration. No turn may run.
func Compact(ctx context.Context, session Prompter) error {
	answer, err := session.Prompt(ctx, acp.PromptRequest{Prompt: []acp.ContentBlock{acp.TextBlock("/compact")}})
	if err != nil {
		return err
	}
	if answer.StopReason != acp.StopReasonEndTurn {
		return fmt.Errorf("the Codex compaction ended with %q", answer.StopReason)
	}
	return nil
}

// Usage is the tokens that one turn used on one model, over all its calls. InputTokens are the ones read outside the
// cache.
type Usage struct {
	Model             string
	InputTokens       int64
	CachedInputTokens int64
	OutputTokens      int64
	ReasoningTokens   int64
}

// ReadUsage reads the tokens of the turn that answer ended, for each model it called. It answers none where Codex
// measured none.
func ReadUsage(answer acp.PromptResponse) []Usage {
	var quota struct {
		Models []struct {
			Model  string `json:"model"`
			Tokens struct {
				Input       int64 `json:"inputTokens"`
				CachedInput int64 `json:"cachedInputTokens"`
				Output      int64 `json:"outputTokens"`
				Reasoning   int64 `json:"reasoningOutputTokens"`
			} `json:"token_count"`
		} `json:"model_usage"`
	}
	if json.Unmarshal(answer.Meta["quota"], &quota) != nil {
		return nil
	}
	var used []Usage
	for _, turn := range quota.Models {
		used = append(used, Usage{
			Model: turn.Model, InputTokens: turn.Tokens.Input, CachedInputTokens: turn.Tokens.CachedInput,
			OutputTokens: turn.Tokens.Output, ReasoningTokens: turn.Tokens.Reasoning,
		})
	}
	return used
}
