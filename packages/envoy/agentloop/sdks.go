package agentloop

import (
	"context"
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
}

// ResponsesSDK is the part of a run on openai-responses that reaches OpenAI's SDK.
// agentloop/responsessdk's SDK is one, which agentloop/protocols registers.
type ResponsesSDK interface {
	Model(baseURL, modelID string, client *http.Client) provider.LanguageModel
	// Options takes the reasoning effort in OpenAI's own words (openaiEffort).
	Options(reasoningEffort string) provider.ProviderOption
	ReasoningOptions(itemID, encrypted string) provider.ProviderOptions
	PhaseOptions(phase string) provider.ProviderOptions
	Breakpoint() provider.ProviderOption
	Meta(metadata provider.ProviderMetadata) (phase, itemID string, encrypted *string)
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
