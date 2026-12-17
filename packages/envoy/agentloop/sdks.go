package agentloop

import (
	"context"
	"net/http"
	"sync/atomic"

	"github.com/grafana/ai-sdk/provider"
)

// AnthropicSDK is the part of a run on anthropic-messages and azure-anthropic that reaches
// Anthropic's SDK: the model each protocol calls, the provider options every call of the run
// carries, and the cache mark the run places (markAnthropicHistory) and moves (prepareStep).
// agentloop/anthropicsdk's SDK is one, which agentloop/protocols registers (UseAnthropic).
type AnthropicSDK interface {
	// Model is the model of an anthropic-messages endpoint at baseURL, called through client.
	Model(baseURL, modelID string, client *http.Client) provider.LanguageModel
	// AzureModel is the model of an azure-anthropic endpoint at baseURL, addressed as
	// deployment, whose credential is the token that token reads, called through client.
	AzureModel(baseURL, modelID, deployment string, token func(context.Context) (string, error), client *http.Client) (provider.LanguageModel, error)
	// Options is the provider options every call of a run carries, at the model's effort in
	// the loop's own words (Model.Effort).
	Options(effort string) provider.ProviderOption
	// CacheMark is the ephemeral cache mark the run puts in a message's provider options, and
	// IsCacheMark is whether a message's "anthropic" provider option is one.
	CacheMark() provider.ProviderOption
	IsCacheMark(option provider.ProviderOption) bool
}

// ResponsesSDK is the part of a run on openai-responses that reaches OpenAI's SDK: the model the
// protocol calls, the provider options every call of the run carries, the part options a
// reasoning item and a phased text go back with (openaiResponsesParts), the prompt cache
// breakpoint the run places (markOpenAIHistory), and the part metadata a reply's blocks are read
// from (textPhase, reasoningBlock). agentloop/responsessdk's SDK is one, which
// agentloop/protocols registers (UseResponses).
type ResponsesSDK interface {
	// Model is the model of an openai-responses endpoint at baseURL, called through client.
	Model(baseURL, modelID string, client *http.Client) provider.LanguageModel
	// Options is the provider options every call of a run carries, at reasoningEffort in
	// OpenAI's own words (openaiEffort).
	Options(reasoningEffort string) provider.ProviderOption
	// ReasoningOptions and PhaseOptions are the part options of a reasoning item, with its id
	// and its encrypted content, and of text, with the phase it was produced in.
	ReasoningOptions(itemID, encrypted string) provider.ProviderOptions
	PhaseOptions(phase string) provider.ProviderOptions
	// Breakpoint is the explicit prompt cache breakpoint the run puts in a part's options.
	Breakpoint() provider.ProviderOption
	// Meta is the phase, the item id and the encrypted content a part's provider metadata
	// carries, each zero where it carries none.
	Meta(metadata provider.ProviderMetadata) (phase, itemID string, encrypted *string)
}

// The SDKs the binary registered, each nil until a package registers one. Runs read them from
// goroutines of their own.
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

// anthropicSDK is the AnthropicSDK the binary registered, and nil where no package registered
// one.
func anthropicSDK() AnthropicSDK {
	if sdk := anthropicUsed.Load(); sdk != nil {
		return *sdk
	}
	return nil
}

// responsesSDK is the ResponsesSDK the binary registered, and nil where no package registered
// one.
func responsesSDK() ResponsesSDK {
	if sdk := responsesUsed.Load(); sdk != nil {
		return *sdk
	}
	return nil
}

// sdkLinked is whether the binary registered the SDK a run on kind calls: an AnthropicSDK for
// anthropic-messages and azure-anthropic, a ResponsesSDK for openai-responses. Every other kind
// calls neither.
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
