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

type SDK struct{}

// Model turns the vendor client's own retries off, so the only retry is the transport's.
func (SDK) Model(baseURL, modelID string, client *http.Client) provider.LanguageModel {
	return anthropic.New(placeholderKey, modelID, anthropic.WithRequestOptions(
		anthropicopt.WithHTTPClient(client), anthropicopt.WithMaxRetries(0), anthropicopt.WithBaseURL(baseURL)))
}

// AzureModel leaves the base URL to the foundry config, which NewAnthropic applies itself.
// client takes the place of the one that config builds, and refuses redirects as that one does.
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

// Options puts a Final reply's schema in output_config.format rather than in a forced json tool,
// which would override the tool choice the last call is made with. The loop's "off" is thinking
// disabled at effort low, the lowest effort the Messages API takes (it refuses none): thinking
// disabled alone still let claude-opus-5-5 stream a thinking block before its text through the
// operator's gateway, where the same call at effort low streamed none. Define's call went from
// 129-313 thinking tokens and its first text at a median of 2.7 s to 0 and 1.0 s, and Rewrite's
// from 451-476 and 5.9 s to 0 and 1.5 s (INFRA-1588).
func (SDK) Options(effort string) provider.ProviderOption {
	options := anthropic.AnthropicOptions{StructuredOutputMode: anthropic.StructuredOutputFormat}
	if effort == "off" {
		options.Thinking = &anthropic.ThinkingConfig{Type: anthropic.ThinkingDisabled}
		options.Effort = "low"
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
