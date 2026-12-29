package responsessdk

import (
	"encoding/json"
	"net/http"

	"github.com/grafana/ai-sdk/provider"
	"github.com/grafana/ai-sdk/providers/openai"
	openaisdk "github.com/openai/openai-go/v3"
	openaiopt "github.com/openai/openai-go/v3/option"
	"github.com/openai/openai-go/v3/responses"
)

const placeholderKey = "read-per-call"

type SDK struct{}

// PromptArrayField is the array of stateless input items this adapter emits.
func (SDK) PromptArrayField() string { return "input" }

func (SDK) Model(baseURL, modelID string, client *http.Client) provider.LanguageModel {
	service := responses.NewResponseService(
		openaiopt.WithHTTPClient(client), openaiopt.WithMaxRetries(0),
		openaiopt.WithBaseURL(baseURL), openaiopt.WithAPIKey(placeholderKey))
	return openai.NewResponsesWithClient(openaisdk.Client{Responses: service}, modelID)
}

func (SDK) Options(reasoningEffort string) provider.ProviderOption {
	store := false
	return openai.OpenAIResponsesOptions{
		ReasoningEffort: reasoningEffort,
		Store:           &store,
		Include:         []string{"reasoning.encrypted_content"},
	}
}

func (SDK) ReasoningOptions(itemID, encrypted string) provider.ProviderOptions {
	return provider.BuildProviderOptions(openai.OpenAIPartOptions{ItemID: itemID, ReasoningEncryptedContent: &encrypted})
}

func (SDK) PhaseOptions(phase string) provider.ProviderOptions {
	return provider.BuildProviderOptions(openai.OpenAIPartOptions{Phase: phase})
}

func (SDK) Breakpoint() provider.ProviderOption {
	return openai.OpenAIPartOptions{PromptCacheBreakpoint: &openai.PromptCacheBreakpoint{Mode: "explicit"}}
}

func (SDK) Meta(metadata provider.ProviderMetadata) (phase, itemID string, encrypted *string) {
	var meta openai.OpenAIPartOptions
	if raw, ok := metadata["openai"]; ok {
		_ = json.Unmarshal(raw, &meta)
	}
	return meta.Phase, meta.ItemID, meta.ReasoningEncryptedContent
}
