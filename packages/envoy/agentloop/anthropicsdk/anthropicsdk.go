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

const placeholderKey = "read-per-call"

type SDK struct{}

func (SDK) Model(baseURL, modelID string, client *http.Client) provider.LanguageModel {
	return anthropic.New(placeholderKey, modelID, anthropic.WithRequestOptions(
		anthropicopt.WithHTTPClient(client), anthropicopt.WithMaxRetries(0), anthropicopt.WithBaseURL(baseURL)))
}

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

func (SDK) Options(effort string) provider.ProviderOption {
	options := anthropic.AnthropicOptions{StructuredOutputMode: anthropic.StructuredOutputFormat}
	switch effort {
	case "off":
		options.Thinking = &anthropic.ThinkingConfig{Type: anthropic.ThinkingDisabled}
		options.Effort = "low"
		return options
	case "thinking-off":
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

func (SDK) CacheMark() provider.ProviderOption {
	return anthropic.CacheControl("ephemeral")
}

func (SDK) IsCacheMark(option provider.ProviderOption) bool {
	_, marked := option.(anthropic.AnthropicCacheControl)
	return marked
}
