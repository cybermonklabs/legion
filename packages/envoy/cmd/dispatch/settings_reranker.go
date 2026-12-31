package main

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/rerank"
)

const (
	rerankerSetting           = "DISPATCH_RERANKER"
	rerankerEndpointSetting   = "DISPATCH_AZURE_RERANK_ENDPOINT"
	rerankerDeploymentSetting = "DISPATCH_AZURE_RERANK_DEPLOYMENT"
	rerankerTimeoutSetting    = "DISPATCH_RERANK_TIMEOUT"
	rerankEverySearchSetting  = "DISPATCH_RERANK_EVERY_SEARCH"
)

var _ = declareSettingGroup(settingGroup{Order: 111, Settings: []setting{
	{Name: rerankerSetting, Required: "no", Description: "Set to `azure` to reorder the top 50 results of a full search that asks for it through a federated Azure AI Foundry deployment; `DISPATCH_RERANK_EVERY_SEARCH=on` reorders those of every full search. A search whose every word is a key such as `SAIL-1` of a project its caller can read, and a search of a bare run ID, one number of 10 or more digits with no kind named, keep their order. Leave unset to keep the fused order. `reverse` is a test control that only dispatchd-test, the build with `-tags testhooks`, takes: it reverses those results without a model call, and reads `DISPATCH_RERANK_TIMEOUT` and no Azure setting."},
	{Name: rerankerEndpointSetting, Required: "when `DISPATCH_RERANKER=azure`", Description: "Base URL of the Azure reranking account, not the embedding account. Use HTTPS, or HTTP on a `.svc.cluster.local` host name; plain HTTP to an IP address is refused."},
	{Name: rerankerDeploymentSetting, Required: "when `DISPATCH_RERANKER=azure`", Description: "Deployment name in the Azure reranking account."},
	{Name: rerankerTimeoutSetting, Required: "when `DISPATCH_RERANKER` is set", Description: "How long a full search waits for the reranker before it keeps its fused order: a positive Go duration below `15s`, the bound on a search statement, such as `500ms`. A slow search waits less: the call ends 5 seconds before the search's own deadline."},
	{Name: rerankEverySearchSetting, Default: "`off`", Required: "no", Description: "`on` reranks every full search; `off` reranks only a full search whose request asks for it. Neither reranks a search whose every word is a key such as `SAIL-1` of a project its caller can read, or a search of a bare run ID, one number of 10 or more digits with no kind named. Dispatch refuses it without `DISPATCH_RERANKER`."},
}})

func collectReranker(env settingValues, problems *settingProblems) core.SearchReranking {
	kind := strings.TrimSpace(env.get(rerankerSetting))
	endpoint := strings.TrimSpace(env.get(rerankerEndpointSetting))
	deployment := strings.TrimSpace(env.get(rerankerDeploymentSetting))
	raw := strings.TrimSpace(env.get(rerankerTimeoutSetting))
	every := env.get(rerankEverySearchSetting)
	var cfg core.SearchReranking
	unread := func(noReranker bool) {
		for _, row := range []struct {
			name, value string
			eachReads   bool
		}{
			{rerankerEndpointSetting, endpoint, false}, {rerankerDeploymentSetting, deployment, false},
			{rerankerTimeoutSetting, raw, true}, {rerankEverySearchSetting, every, true},
		} {
			if row.value != "" && (noReranker || !row.eachReads) {
				problems.add(row.name, "conflict", fmt.Errorf("%s is not read by the selected reranker", row.name))
			}
		}
	}
	switch kind {
	case "":
		if endpoint != "" || deployment != "" || raw != "" || every != "" {
			problems.add(rerankerSetting, "required", errors.New("DISPATCH_RERANKER is required when a reranker setting is set"))
		}
		unread(true)
		return cfg
	case "azure":
		if endpoint == "" {
			problems.add(rerankerEndpointSetting, "required", errors.New("DISPATCH_AZURE_RERANK_ENDPOINT is required for the Azure reranker"))
		} else if _, err := httpURLSetting(rerankerEndpointSetting, "the reranker endpoint", endpoint); err != nil {
			problems.invalid(rerankerEndpointSetting, err)
		} else if u, err := url.Parse(endpoint); err != nil || (u.Scheme != "https" && (u.Scheme != "http" || !clusterServiceName(u.Hostname()))) || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
			problems.invalid(rerankerEndpointSetting, errors.New("DISPATCH_AZURE_RERANK_ENDPOINT needs HTTPS, or HTTP on a .svc.cluster.local host name that is not an IP address, with no query or fragment"))
		}
		if deployment == "" {
			problems.add(rerankerDeploymentSetting, "required", errors.New("DISPATCH_AZURE_RERANK_DEPLOYMENT is required for the Azure reranker"))
		}
	case "reverse":
		if testReranker() == nil {
			problems.invalid(rerankerSetting, fmt.Errorf("%s=reverse is a test control of dispatchd-test, the build with -tags testhooks, and this build refuses it", rerankerSetting))
		}
		unread(false)
	default:
		problems.invalid(rerankerSetting, fmt.Errorf("%s must be azure, reverse or unset", rerankerSetting))
		unread(true)
		return cfg
	}
	timeout, err := time.ParseDuration(raw)
	if err != nil || timeout <= 0 || timeout >= searchkit.SearchStatementBound {
		problems.invalid(rerankerTimeoutSetting, fmt.Errorf("DISPATCH_RERANK_TIMEOUT must be a positive Go duration below %s, the bound on a search statement, when DISPATCH_RERANKER is set", searchkit.SearchStatementBound))
	}
	everySearch, err := settingOn(env, rerankEverySearchSetting)
	problems.invalid(rerankEverySearchSetting, err)
	if kind == "reverse" {
		return core.SearchReranking{Client: testReranker(), Timeout: timeout, EverySearch: everySearch}
	}
	signIn := readAzureSignIn(env)
	switch {
	case len(signIn.set) == 0:
		problems.group("required", fmt.Errorf("%s=azure needs the keyless Azure sign-in (%s): the reranker takes no API key", rerankerSetting, azureKeylessNames), signIn.missing...)
		return cfg
	case len(signIn.missing) > 0:
		problems.group("required", signIn.refusePartial(), signIn.missing...)
		return cfg
	}
	if problems.has(rerankerEndpointSetting) || problems.has(rerankerDeploymentSetting) || problems.has(rerankerTimeoutSetting) || problems.has(rerankEverySearchSetting) {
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
	return core.SearchReranking{Client: client, Timeout: timeout, EverySearch: everySearch}
}

func clusterServiceName(host string) bool {
	host = strings.ToLower(host)
	if _, err := netip.ParseAddr(host); err == nil || strings.ContainsAny(host, ":%") {
		return false
	}
	return strings.HasSuffix(host, ".svc.cluster.local")
}
