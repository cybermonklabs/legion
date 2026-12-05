// Package anthropicsdk is agentloop's AnthropicSDK: the part of a run on anthropic-messages and
// azure-anthropic that reaches Grafana's Anthropic and Azure providers and Anthropic's own SDK. It
// imports no part of agentloop, so agentloop's own tests register it with no import cycle. A
// binary registers it through agentloop/protocols.
package anthropicsdk

import (
	"context"
	"net/http"

	anthropicopt "github.com/anthropics/anthropic-sdk-go/option"
	"github.com/grafana/ai-sdk/provider"
	"github.com/grafana/ai-sdk/providers/anthropic"
	"github.com/grafana/ai-sdk/providers/azure"
	"github.com/grafana/ai-sdk/providers/azure/foundry"
)

// placeholderKey is the key the anthropic-messages client is built with; agentloop's transport
// puts the token it reads for the attempt in its place on every request.
const placeholderKey = "read-per-call"

// SDK is agentloop.AnthropicSDK on Grafana's Anthropic and Azure providers.
type SDK struct{}

// Model is the model of an anthropic-messages endpoint at baseURL, called through client, which
// puts the token on every request, with the vendor client's own retries off, so the only retry is
// the transport's.
func (SDK) Model(baseURL, modelID string, client *http.Client) provider.LanguageModel {
	return anthropic.New(placeholderKey, modelID, anthropic.WithRequestOptions(
		anthropicopt.WithHTTPClient(client), anthropicopt.WithMaxRetries(0), anthropicopt.WithBaseURL(baseURL)))
}

// AzureModel is the model of an azure-anthropic endpoint at baseURL, addressed as deployment, with
// the vendor client's own retries off. The foundry config owns the base URL, which NewAnthropic
// applies itself, and its credential is the token that token reads. client takes the place of
// the one that config builds, and refuses redirects as that one does.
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

// Options is Anthropic's adaptive thinking with summarized display, at the model's effort, and
// thinking off where the run asks for none. A Final reply's schema rides in output_config.format
// rather than in a forced json tool, which would override the tool choice the last call is made
// with.
func (SDK) Options(effort string) provider.ProviderOption {
	options := anthropic.AnthropicOptions{StructuredOutputMode: anthropic.StructuredOutputFormat}
	if effort == "off" {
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

// CacheMark is Anthropic's ephemeral cache mark, which goes in a message's provider options.
func (SDK) CacheMark() provider.ProviderOption {
	return anthropic.CacheControl("ephemeral")
}

// IsCacheMark is whether option, a message's "anthropic" provider option, is a cache mark.
func (SDK) IsCacheMark(option provider.ProviderOption) bool {
	_, marked := option.(anthropic.AnthropicCacheControl)
	return marked
}
