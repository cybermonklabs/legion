// Package anthropicsdk is agentloop's AnthropicSDK: the part of a run on anthropic-messages and
// azure-anthropic that reaches Grafana's Anthropic and Azure providers and Anthropic's own SDK. It
// imports no part of agentloop, so agentloop's own tests register it with no import cycle. A
// binary registers it through agentloop/protocols.
package anthropicsdk

import (
	"context"
	"encoding/json"
	"net/http"

	anthropicapi "github.com/anthropics/anthropic-sdk-go"
	anthropicopt "github.com/anthropics/anthropic-sdk-go/option"
	"github.com/grafana/ai-sdk/provider"
	"github.com/grafana/ai-sdk/providers/anthropic"
	"github.com/grafana/ai-sdk/providers/azure"
	"github.com/grafana/ai-sdk/providers/azure/foundry"
)

// placeholderKey is the key the anthropic-messages client is built with; agentloop's transport
// puts the token it reads for the attempt in its place on every request.
const placeholderKey = "read-per-call"

type SDK struct{}

// PromptArrayField is the array of grouped turns this adapter emits.
func (SDK) PromptArrayField() string { return "messages" }

// Model turns the vendor client's own retries off, so the only retry is the transport's.
func (SDK) Model(baseURL, modelID string, client *http.Client) provider.LanguageModel {
	return anthropic.New(placeholderKey, modelID, anthropic.WithRequestOptions(
		anthropicopt.WithHTTPClient(client), anthropicopt.WithMaxRetries(0), anthropicopt.WithBaseURL(baseURL)))
}

// AzureModel leaves the base URL to the foundry config, which NewAnthropic applies itself.
// client takes the place of the one that config builds, and refuses redirects as that one does.
func (SDK) AzureModel(baseURL, modelID, deployment string, token func(context.Context) (string, error), client *http.Client) (provider.LanguageModel, error) {
	config := foundry.Config{BaseURL: baseURL, Credential: func(ctx context.Context) (foundry.Credential, error) {
		read, err := token(ctx)
		if err != nil {
			return foundry.Credential{}, err
		}
		return foundry.Credential{AuthToken: read}, nil
	}}
	return azure.NewAnthropic(config, modelID, deployment, anthropic.WithRequestOptions(
		anthropicopt.WithHTTPClient(client), anthropicopt.WithMaxRetries(0)))
}

// Options puts a Final reply's schema in output_config.format rather than in a forced json tool,
// which would override the tool choice the last call is made with. The loop's "off" is thinking
// disabled at effort low, the lowest effort the Messages API takes (it refuses none). A model that
// always thinks, such as claude-opus-5-5 behind the operator's LiteLLM gateway, has its disabled
// thinking dropped and runs adaptive thinking, so the low effort is what keeps that thinking short;
// effort applies to the reply's text too. Low effort limits thinking and does not promise none.
// The loop's "thinking-off" (agentloop.EffortThinkingOff, named here as a word since this package
// imports no part of agentloop) is thinking disabled with no effort, the provider's default for
// the rest of the reply.
func (SDK) Options(effort string) provider.ProviderOption {
	options := anthropic.AnthropicOptions{StructuredOutputMode: anthropic.StructuredOutputFormat}
	switch effort {
	case "off":
		options.Thinking = &anthropic.ThinkingConfig{Type: anthropic.ThinkingDisabled}
		options.Effort = "low"
		return options
	case "thinking-off":
		options.Thinking = &anthropic.ThinkingConfig{Type: anthropic.ThinkingDisabled}
		return options
	}
	if effort == "minimal" {
		effort = "low"
	}
	options.Effort = effort
	options.Thinking = &anthropic.ThinkingConfig{Type: anthropic.ThinkingAdaptive, Display: anthropic.ThinkingDisplaySummarized}
	return options
}

func (SDK) CacheMark() provider.ProviderOption {
	return anthropic.CacheControl("ephemeral")
}

func (SDK) IsCacheMark(option provider.ProviderOption) bool {
	_, marked := option.(anthropic.AnthropicCacheControl)
	return marked
}

func (SDK) ToolChanges(removed, added []string) provider.ProviderOption {
	changes := make([]anthropic.ToolChange, 0, len(removed)+len(added))
	for _, name := range removed {
		changes = append(changes, anthropic.ToolChange{Type: anthropic.ToolRemoval, ToolName: name})
	}
	for _, name := range added {
		changes = append(changes, anthropic.ToolChange{Type: anthropic.ToolAddition, ToolName: name})
	}
	return anthropic.AnthropicSystemMessageOptions{ToolChanges: changes}
}

// Content reads a stream's content blocks with Anthropic's own SDK, whose Accumulate puts each
// delta into the wire JSON of the block it belongs to and leaves every other byte of that JSON as
// the start event carried it.
func (SDK) Content() interface {
	Add(event json.RawMessage) error
	Blocks() []json.RawMessage
} {
	return &content{}
}

// content is one stream's content blocks: message is the message its events built so far, and
// blocks the blocks Blocks last read off it, read again once an event has come since (read).
type content struct {
	message anthropicapi.BetaMessage
	blocks  []json.RawMessage
	read    bool
}

func (c *content) Add(event json.RawMessage) error {
	var e anthropicapi.BetaRawMessageStreamEventUnion
	if err := e.UnmarshalJSON(event); err != nil {
		return err
	}
	c.read = false
	return c.message.Accumulate(e)
}

func (c *content) Blocks() []json.RawMessage {
	if !c.read {
		c.blocks = make([]json.RawMessage, len(c.message.Content))
		for i, block := range c.message.Content {
			c.blocks[i] = json.RawMessage(block.RawJSON())
		}
		c.read = true
	}
	return c.blocks
}
