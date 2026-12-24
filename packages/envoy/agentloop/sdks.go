package agentloop

import (
	"context"
	"net/http"
	"sync/atomic"

	"github.com/grafana/ai-sdk/provider"
)

const FinishToolCalls = string(provider.FinishReasonToolCalls)

type AnthropicSDK interface {
	Model(baseURL, modelID string, client *http.Client) provider.LanguageModel
	AzureModel(baseURL, modelID, deployment string, token func(context.Context) (string, error), client *http.Client) (provider.LanguageModel, error)
	Options(effort string) provider.ProviderOption
	CacheMark() provider.ProviderOption
	IsCacheMark(option provider.ProviderOption) bool
}

type ResponsesSDK interface {
	Model(baseURL, modelID string, client *http.Client) provider.LanguageModel
	Options(reasoningEffort string) provider.ProviderOption
	ReasoningOptions(itemID, encrypted string) provider.ProviderOptions
	PhaseOptions(phase string) provider.ProviderOptions
	Breakpoint() provider.ProviderOption
	Meta(metadata provider.ProviderMetadata) (phase, itemID string, encrypted *string)
}

var (
	anthropicUsed atomic.Pointer[AnthropicSDK]
	responsesUsed atomic.Pointer[ResponsesSDK]
)

func UseAnthropic(sdk AnthropicSDK) { anthropicUsed.Store(&sdk) }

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
