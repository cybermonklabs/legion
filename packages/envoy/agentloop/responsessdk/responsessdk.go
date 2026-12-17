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

// SDK is agentloop.ResponsesSDK on Grafana's OpenAI provider.
type SDK struct{}

// Model is the model of an openai-responses endpoint at baseURL, called through client, which
// puts the token on every request, with the vendor client's own retries off, so the only retry is
// the transport's.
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

// Options is a stateless Responses call (store false, the reasoning's encrypted content returned
// so the next call can carry it) at reasoningEffort, in OpenAI's own words.
func (SDK) Options(reasoningEffort string) provider.ProviderOption {
	store := false
	return openai.OpenAIResponsesOptions{
		ReasoningEffort: reasoningEffort,
		Store:           &store,
		Include:         []string{"reasoning.encrypted_content"},
	}
}

// ReasoningOptions is the part options of a reasoning item that goes back as it came: its id and
// its encrypted content.
func (SDK) ReasoningOptions(itemID, encrypted string) provider.ProviderOptions {
	return provider.BuildProviderOptions(openai.OpenAIPartOptions{ItemID: itemID, ReasoningEncryptedContent: &encrypted})
}

// PhaseOptions is the part options of text that goes back with the phase it was produced in.
func (SDK) PhaseOptions(phase string) provider.ProviderOptions {
	return provider.BuildProviderOptions(openai.OpenAIPartOptions{Phase: phase})
}

// Breakpoint is an explicit prompt cache breakpoint, which goes in a part's provider options.
func (SDK) Breakpoint() provider.ProviderOption {
	return openai.OpenAIPartOptions{PromptCacheBreakpoint: &openai.PromptCacheBreakpoint{Mode: "explicit"}}
}

// Meta is the phase, the item id and the encrypted content the OpenAI provider put in a part's
// own metadata, each zero where it put none. The SDK's own type names every field, so a key is
// never spelled out here.
func (SDK) Meta(metadata provider.ProviderMetadata) (phase, itemID string, encrypted *string) {
	var meta openai.OpenAIPartOptions
	if raw, ok := metadata["openai"]; ok {
		_ = json.Unmarshal(raw, &meta)
	}
	return meta.Phase, meta.ItemID, meta.ReasoningEncryptedContent
}
