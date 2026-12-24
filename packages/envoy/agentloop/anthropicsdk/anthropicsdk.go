package anthropicsdk

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	anthropicapi "github.com/anthropics/anthropic-sdk-go"
	anthropicopt "github.com/anthropics/anthropic-sdk-go/option"
	"github.com/grafana/ai-sdk/provider"
	"github.com/grafana/ai-sdk/providers/anthropic"
	"github.com/grafana/ai-sdk/providers/azure"
	"github.com/grafana/ai-sdk/providers/azure/foundry"
)

const placeholderKey = "read-per-call"

type SDK struct{}

// PromptArrayField is the array of grouped turns this adapter emits.
func (SDK) PromptArrayField() string { return "messages" }

func (SDK) Model(baseURL, modelID string, client *http.Client) provider.LanguageModel {
	return anthropic.New(placeholderKey, modelID, anthropic.WithRequestOptions(
		anthropicopt.WithHTTPClient(client), anthropicopt.WithMaxRetries(0), anthropicopt.WithBaseURL(baseURL)))
}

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

// Content reads a stream's content blocks with Anthropic's SDK, which retains
// provider fields in the original block JSON when it applies the deltas.
func (SDK) Content() interface {
	Add(event json.RawMessage) error
	Blocks() []json.RawMessage
} {
	return &content{}
}

// content is one stream's content blocks: message is the message its events built so far, and
// blocks the blocks Blocks last read off it, read again once an event has come since (read).
type content struct {
	message      anthropicapi.BetaMessage
	blocks       []json.RawMessage
	read         bool
	pending      strings.Builder
	pendingIndex int64
	thinking     bool
}

func (c *content) Add(event json.RawMessage) error {
	var e anthropicapi.BetaRawMessageStreamEventUnion
	if err := e.UnmarshalJSON(event); err != nil {
		return err
	}
	c.read = false
	if e.Type == "content_block_delta" && e.Index >= 0 && e.Index < int64(len(c.message.Content)) {
		thinking := e.Delta.Type == "thinking_delta"
		if thinking || e.Delta.Type == "text_delta" {
			if c.pendingIndex != e.Index || c.thinking != thinking {
				c.flushText()
			}
			c.pendingIndex, c.thinking = e.Index, thinking
			if thinking {
				c.pending.WriteString(e.Delta.Thinking)
			} else {
				c.pending.WriteString(e.Delta.Text)
			}
			return nil
		}
	}
	c.flushText()
	return c.message.Accumulate(e)
}

// Accumulate concatenates immutable strings on each text delta. Join a run of
// text or thinking for one block in a builder instead. The SDK still refreshes
// that block's raw JSON on a block or message stop, and handles all other events.
func (c *content) flushText() {
	if c.pending.Len() == 0 {
		return
	}
	block := &c.message.Content[c.pendingIndex]
	if c.thinking {
		block.Thinking += c.pending.String()
	} else {
		block.Text += c.pending.String()
	}
	c.pending.Reset()
}

func (c *content) Blocks() []json.RawMessage {
	c.flushText()
	if !c.read {
		c.blocks = make([]json.RawMessage, len(c.message.Content))
		for i, block := range c.message.Content {
			c.blocks[i] = json.RawMessage(block.RawJSON())
		}
		c.read = true
	}
	return c.blocks
}
