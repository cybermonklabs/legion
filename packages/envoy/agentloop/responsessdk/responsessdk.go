// Package responsessdk is agentloop's ResponsesSDK: the part of a run on openai-responses that
// reaches Grafana's OpenAI provider and OpenAI's own SDK, openai-go. It imports no part of
// agentloop, so agentloop's own tests register it with no import cycle. A binary registers it
// through agentloop/protocols.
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

// placeholderKey is the key the Responses service is built with; agentloop's transport puts the
// token it reads for the attempt in its place on every request.
const placeholderKey = "read-per-call"

type SDK struct{}

// Model turns the vendor client's own retries off, so the only retry is the transport's.
func (SDK) Model(baseURL, modelID string, client *http.Client) provider.LanguageModel {
	// openai-go's own client reads a base URL, a key, an organization, a project and
	// whatever headers OPENAI_CUSTOM_HEADERS names from the environment, and puts
	// them on every call it makes. Its Responses service reads none of them: it is
	// built from these options alone, so nothing the run sends comes from the
	// environment and no header has to be taken off again.
	service := responses.NewResponseService(
		openaiopt.WithHTTPClient(client), openaiopt.WithMaxRetries(0),
		openaiopt.WithBaseURL(baseURL), openaiopt.WithAPIKey(placeholderKey))
	return openai.NewResponsesWithClient(openaisdk.Client{Responses: service}, modelID)
}

// Options makes the call stateless: store false, and the reasoning's encrypted content returned
// so the next call can carry it.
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

// Meta reads the metadata through the SDK's own type, which names every field, so a key is never
// spelled out here.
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
