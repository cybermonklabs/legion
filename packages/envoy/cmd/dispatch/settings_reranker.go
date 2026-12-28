package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/rerank"
)

const (
	rerankerSetting           = "DISPATCH_RERANKER"
	rerankerEndpointSetting   = "DISPATCH_AZURE_RERANK_ENDPOINT"
	rerankerDeploymentSetting = "DISPATCH_AZURE_RERANK_DEPLOYMENT"
	rerankerTimeoutSetting    = "DISPATCH_RERANK_TIMEOUT"
)

var _ = declareSettingGroup(settingGroup{Order: 101, Settings: []setting{
	{Name: rerankerSetting, Required: "no", Description: "Set to `azure` to reorder the top 50 results of full searches through a federated Azure AI Foundry deployment. Leave unset to keep the fused order. `reverse` is a test control and requires `DISPATCH_TEST_HOOKS=1`."},
	{Name: rerankerEndpointSetting, Required: "when `DISPATCH_RERANKER=azure`", Description: "Base URL of the Azure reranking account, not the embedding account. Use HTTPS, or HTTP on a `.svc.cluster.local` host."},
	{Name: rerankerDeploymentSetting, Required: "when `DISPATCH_RERANKER=azure`", Description: "Deployment name in the Azure reranking account."},
	{Name: rerankerTimeoutSetting, Required: "when `DISPATCH_RERANKER` is set", Description: "Positive Go duration for the reranker. After this time full search keeps its fused order."},
}})

func collectReranker(env settingValues, testHooks bool, problems *settingProblems) api.SearchReranking {
	kind := strings.TrimSpace(env.get(rerankerSetting))
	endpoint := strings.TrimSpace(env.get(rerankerEndpointSetting))
	deployment := strings.TrimSpace(env.get(rerankerDeploymentSetting))
	raw := strings.TrimSpace(env.get(rerankerTimeoutSetting))
	var cfg api.SearchReranking
	unread := func(includeTimeout bool) {
		for _, row := range []struct{ name, value string }{
			{rerankerEndpointSetting, endpoint}, {rerankerDeploymentSetting, deployment}, {rerankerTimeoutSetting, raw},
		} {
			if row.value != "" && (includeTimeout || row.name != rerankerTimeoutSetting) {
				problems.add(row.name, "conflict", errors.New("setting is not read by the selected reranker"))
			}
		}
	}
	switch kind {
	case "":
		if endpoint != "" || deployment != "" || raw != "" {
			problems.add(rerankerSetting, "required", errors.New("DISPATCH_RERANKER is required when a reranker setting is set"))
		}
		unread(true)
		return cfg
	case "azure":
		if endpoint == "" {
			problems.add(rerankerEndpointSetting, "required", errors.New("DISPATCH_AZURE_RERANK_ENDPOINT is required for the Azure reranker"))
		} else if _, err := httpURLSetting(rerankerEndpointSetting, "the reranker endpoint", endpoint); err != nil {
			problems.invalid(rerankerEndpointSetting, err)
		} else if u, err := url.Parse(endpoint); err != nil || (u.Scheme != "https" && (u.Scheme != "http" || !strings.HasSuffix(strings.ToLower(u.Hostname()), ".svc.cluster.local"))) || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
			problems.invalid(rerankerEndpointSetting, errors.New("DISPATCH_AZURE_RERANK_ENDPOINT needs HTTPS or HTTP on a .svc.cluster.local host, with no query or fragment"))
		}
		if deployment == "" {
			problems.add(rerankerDeploymentSetting, "required", errors.New("DISPATCH_AZURE_RERANK_DEPLOYMENT is required for the Azure reranker"))
		}
	case "reverse":
		if !testHooks {
			problems.invalid(rerankerSetting, errors.New("DISPATCH_TEST_HOOKS=1 required with DISPATCH_RERANKER=reverse"))
		}
		unread(false)
	default:
		problems.invalid(rerankerSetting, fmt.Errorf("%s must be azure, reverse or unset", rerankerSetting))
		unread(true)
		return cfg
	}
	timeout, err := time.ParseDuration(raw)
	if err != nil || timeout <= 0 {
		problems.invalid(rerankerTimeoutSetting, errors.New("DISPATCH_RERANK_TIMEOUT must be a positive Go duration when DISPATCH_RERANKER is set"))
	}
	if kind == "reverse" {
		return api.SearchReranking{Client: reverseSearcher{}, Timeout: timeout}
	}
	signIn := readAzureSignIn(env)
	if len(signIn.missing) > 0 {
		problems.group("required", signIn.refusePartial(), signIn.missing...)
		return cfg
	}
	if problems.has(rerankerEndpointSetting) || problems.has(rerankerDeploymentSetting) || problems.has(rerankerTimeoutSetting) {
		return cfg
	}
	tokens, err := embed.NewEntraTokenSource(embed.EntraConfig{
		TenantID: signIn.TenantID, ClientID: signIn.ClientID, TokenFile: signIn.TokenFile, Scope: embed.DefaultEntraScope,
	})
	if err != nil {
		problems.invalid(rerankerSetting, err)
		return cfg
	}
	client, err := rerank.NewAzure(rerank.AzureConfig{Endpoint: endpoint, Deployment: deployment, Tokens: tokens})
	if err != nil {
		problems.invalid(rerankerSetting, err)
		return cfg
	}
	return api.SearchReranking{Client: client, Timeout: timeout}
}

type reverseSearcher struct{}

func (reverseSearcher) Identity() string { return "reverse" }

func (reverseSearcher) Rerank(_ context.Context, _ string, in []rerank.Input) ([]int, error) {
	order := make([]int, len(in))
	for i := range order {
		order[i] = len(order) - i - 1
	}
	return order, nil
}
