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

// Options makes stateless calls and optionally appends a compaction trigger.
func (SDK) Options(reasoningEffort string, compactionTrigger bool) provider.ProviderOption {
	store := false
	options := openai.OpenAIResponsesOptions{
		ReasoningEffort: reasoningEffort,
		Store:           &store,
		Include:         []string{"reasoning.encrypted_content"},
	}
	if compactionTrigger {
		options.CompactionTrigger = &compactionTrigger
	}
	return options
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

func (SDK) CompactionMeta(metadata provider.ProviderMetadata) (itemID string, encrypted *string, ok bool) {
	var meta openai.OpenAIPartOptions
	raw, ok := metadata["openai"]
	if !ok || json.Unmarshal(raw, &meta) != nil || meta.ItemID == "" {
		return "", nil, false
	}
	return meta.ItemID, meta.EncryptedContent, true
}

func (SDK) CompactionPart(itemID, encrypted string) provider.ContentPart {
	return provider.ContentPart{
		Type: provider.ContentPartTypeCustom,
		Kind: "openai.compaction",
		ProviderOptions: provider.BuildProviderOptions(openai.OpenAIPartOptions{
			ItemID: itemID, EncryptedContent: &encrypted,
		}),
	}
}
