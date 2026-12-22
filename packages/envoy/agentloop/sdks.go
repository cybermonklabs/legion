package agentloop

import (
	"context"
	"encoding/json"
	"net/http"
	"sync/atomic"

	"github.com/grafana/ai-sdk/provider"
)

// FinishToolCalls is Step.Finish of a call whose reply asked for tools.
const FinishToolCalls = string(provider.FinishReasonToolCalls)

// AnthropicSDK is the part of a run on anthropic-messages and azure-anthropic that reaches
// Anthropic's SDK. agentloop/anthropicsdk's SDK is one, which agentloop/protocols registers.
type AnthropicSDK interface {
	Model(baseURL, modelID string, client *http.Client) provider.LanguageModel
	AzureModel(baseURL, modelID, deployment string, token func(context.Context) (string, error), client *http.Client) (provider.LanguageModel, error)
	// Options takes the effort in the loop's own words (Model.Effort), not the vendor's.
	Options(effort string) provider.ProviderOption
	CacheMark() provider.ProviderOption
	IsCacheMark(option provider.ProviderOption) bool
	// ToolChanges is the option of a mid-conversation system message that withdraws the tools
	// removed and offers the tools added again, in that order.
	ToolChanges(removed, added []string) provider.ProviderOption
	// Content is a new reader of one Messages API stream's content blocks.
	Content() AnthropicContent
}

// AnthropicContent is the content blocks of one Messages API stream, built from the stream's
// events as they come: each block is the provider's own JSON, the content_block its start event
// carried with what its deltas carried put in (the text, the thinking, the signature, the tool
// input as the model wrote it, the citations, a compaction's content), every other byte of it as
// the provider sent it. It is an alias of an interface literal so that agentloop/anthropicsdk,
// which imports no part of agentloop, can name the type its Content returns.
type AnthropicContent = interface {
	// Add reads one event: the JSON its data line carried, as the provider sent it. An event of a
	// type that carries no content block changes nothing. An error is an event that could not be
	// read, or one for a block that never started.
	Add(event json.RawMessage) error
	// Blocks is the blocks the events read so far carry, in the order the stream started them.
	Blocks() []json.RawMessage
}

// ResponsesSDK is the part of a run on openai-responses that reaches OpenAI's SDK.
// agentloop/responsessdk's SDK is one, which agentloop/protocols registers.
type ResponsesSDK interface {
	Model(baseURL, modelID string, client *http.Client) provider.LanguageModel
	// Options takes the reasoning effort in OpenAI's own words (openaiEffort) and whether
	// the input should end in a compaction trigger.
	Options(reasoningEffort string, compactionTrigger bool) provider.ProviderOption
	ReasoningOptions(itemID, encrypted string) provider.ProviderOptions
	PhaseOptions(phase string) provider.ProviderOptions
	Breakpoint() provider.ProviderOption
	Meta(metadata provider.ProviderMetadata) (phase, itemID string, encrypted *string)
	CompactionMeta(metadata provider.ProviderMetadata) (itemID string, encrypted *string, ok bool)
	CompactionPart(itemID, encrypted string) provider.ContentPart
}

// Runs read the registered SDKs from goroutines of their own.
var (
	anthropicUsed atomic.Pointer[AnthropicSDK]
	responsesUsed atomic.Pointer[ResponsesSDK]
)

// UseAnthropic registers sdk as the SDK every run on anthropic-messages and azure-anthropic
// calls. A binary calls it once, at init, before any run: agentloop/protocols does.
func UseAnthropic(sdk AnthropicSDK) { anthropicUsed.Store(&sdk) }

// UseResponses registers sdk as the SDK every run on openai-responses calls. A binary calls it
// once, at init, before any run: agentloop/protocols does.
func UseResponses(sdk ResponsesSDK) { responsesUsed.Store(&sdk) }

func anthropicSDK() AnthropicSDK {
	if sdk := anthropicUsed.Load(); sdk != nil {
		return *sdk
	}
	return nil
}

func responsesSDK() ResponsesSDK {
	if sdk := responsesUsed.Load(); sdk != nil {
		return *sdk
	}
	return nil
}

func sdkLinked(kind Kind) bool {
	switch {
	case anthropicKind(kind):
		return anthropicSDK() != nil
	case kind == OpenAIResponses:
		return responsesSDK() != nil
	default:
		return true
	}
}
