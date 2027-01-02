package main

import (
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"net/url"
	"slices"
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

var rerankerKinds = map[string]func(settingValues, *settingProblems) rerank.Reranker{"azure": collectAzureReranker}

func collectReranker(env settingValues, problems *settingProblems) core.SearchReranking {
	kind := strings.TrimSpace(env.get(rerankerSetting))
	collect := rerankerKinds[kind]
	if collect == nil {
		unread := slices.DeleteFunc([]string{rerankerEndpointSetting, rerankerDeploymentSetting, rerankerTimeoutSetting, rerankEverySearchSetting},
			func(name string) bool { return strings.TrimSpace(env.get(name)) == "" })
		switch {
		case kind != "":
			problems.invalid(rerankerSetting, fmt.Errorf("%s must be %s or unset", rerankerSetting, strings.Join(slices.Sorted(maps.Keys(rerankerKinds)), ", ")))
		case len(unread) > 0:
			problems.add(rerankerSetting, "required", errors.New("DISPATCH_RERANKER is required when a reranker setting is set"))
		}
		refuseUnreadByReranker(env, problems, unread...)
		return core.SearchReranking{}
	}
	client := collect(env, problems)
	timeout, err := time.ParseDuration(strings.TrimSpace(env.get(rerankerTimeoutSetting)))
	if err != nil || timeout <= 0 || timeout >= searchkit.SearchStatementBound {
		problems.invalid(rerankerTimeoutSetting, fmt.Errorf("DISPATCH_RERANK_TIMEOUT must be a positive Go duration below %s, the bound on a search statement, when DISPATCH_RERANKER is set", searchkit.SearchStatementBound))
	}
	everySearch, err := settingOn(env, rerankEverySearchSetting)
	problems.invalid(rerankEverySearchSetting, err)
	return core.SearchReranking{Client: client, Timeout: timeout, EverySearch: everySearch}
}

func refuseUnreadByReranker(env settingValues, problems *settingProblems, names ...string) {
	for _, name := range names {
		if strings.TrimSpace(env.get(name)) != "" {
			problems.add(name, "conflict", fmt.Errorf("%s is not read by the selected reranker", name))
		}
	}
}

func collectAzureReranker(env settingValues, problems *settingProblems) rerank.Reranker {
	endpoint := strings.TrimSpace(env.get(rerankerEndpointSetting))
	deployment := strings.TrimSpace(env.get(rerankerDeploymentSetting))
	if endpoint == "" {
		problems.add(rerankerEndpointSetting, "required", errors.New("DISPATCH_AZURE_RERANK_ENDPOINT is required for the Azure reranker"))
	} else if _, err := httpURLSetting(rerankerEndpointSetting, "the reranker endpoint", endpoint); err != nil {
		problems.invalid(rerankerEndpointSetting, err)
	} else if u, _ := url.Parse(endpoint); u.Scheme != "https" && (u.Scheme != "http" || !clusterServiceName(u.Hostname())) {
		problems.invalid(rerankerEndpointSetting, errors.New("DISPATCH_AZURE_RERANK_ENDPOINT needs HTTPS, or HTTP on a .svc.cluster.local host name that is not an IP address"))
	}
	if deployment == "" {
		problems.add(rerankerDeploymentSetting, "required", errors.New("DISPATCH_AZURE_RERANK_DEPLOYMENT is required for the Azure reranker"))
	}
	signIn := readAzureSignIn(env)
	switch {
	case len(signIn.set) == 0:
		problems.group("required", fmt.Errorf("%s=azure needs the keyless Azure sign-in (%s): the reranker takes no API key", rerankerSetting, azureKeylessNames), signIn.missing...)
		return nil
	case len(signIn.missing) > 0:
		problems.group("required", signIn.refusePartial(), signIn.missing...)
		return nil
	}
	if problems.has(rerankerEndpointSetting, rerankerDeploymentSetting) {
		return nil
	}
	tokens, err := embed.NewEntraTokenSource(embed.EntraConfig{
		TenantID: signIn.TenantID, ClientID: signIn.ClientID, TokenFile: signIn.TokenFile, Scope: embed.DefaultEntraScope,
	})
	if err != nil {
		problems.invalid(rerankerSetting, err)
		return nil
	}
	client, err := rerank.NewAzure(rerank.AzureConfig{Endpoint: endpoint, Deployment: deployment, Tokens: tokens})
	if err != nil {
		problems.invalid(rerankerSetting, err)
		return nil
	}
	return client
}

func clusterServiceName(host string) bool {
	host = strings.ToLower(host)
	if _, err := netip.ParseAddr(host); err == nil || strings.ContainsAny(host, ":%") {
		return false
	}
	return strings.HasSuffix(host, ".svc.cluster.local")
}
