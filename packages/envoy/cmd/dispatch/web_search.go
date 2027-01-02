package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"strings"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/websearch"
)

const (
	webSearchKindSetting     = "DISPATCH_WEB_SEARCH_KIND"
	webSearchEndpointSetting = "DISPATCH_WEB_SEARCH_ENDPOINT"
	webSearchKeyFileSetting  = "DISPATCH_WEB_SEARCH_KEY_FILE"
)

type webSearchSettings struct {
	Kind     string
	Endpoint string
	KeyFile  string
}

func readWebSearch(env settingValues, problems *settingProblems) webSearchSettings {
	settings := webSearchSettings{
		Kind:     strings.TrimSpace(env.get(webSearchKindSetting)),
		Endpoint: strings.TrimSuffix(strings.TrimSpace(env.get(webSearchEndpointSetting)), "/"),
		KeyFile:  strings.TrimSpace(env.get(webSearchKeyFileSetting)),
	}
	if settings.Kind == "" {
		for _, named := range []struct{ setting, value string }{
			{webSearchEndpointSetting, settings.Endpoint}, {webSearchKeyFileSetting, settings.KeyFile},
		} {
			if named.value != "" {
				problems.add(webSearchKindSetting, "required", errors.New(webSearchKindSetting+" is required when "+
					named.setting+" is set: it names which search service that setting configures, one of "+
					strings.Join(websearch.Kinds(), ", ")))
			}
		}
		return settings
	}
	if _, held := websearch.New(websearch.Config{Kind: settings.Kind, Key: webSearchNoKey}); errors.Is(held, websearch.ErrNoKind) {
		problems.invalid(webSearchKindSetting, fmt.Errorf("%s=%q is no search service this build holds, which are %s",
			webSearchKindSetting, settings.Kind, strings.Join(websearch.Kinds(), ", ")))
	}
	if settings.Endpoint != "" {
		parsed, err := url.Parse(settings.Endpoint)
		switch {
		case err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https"):
			problems.invalid(webSearchEndpointSetting, fmt.Errorf("%s=%q is no http or https address of the search service",
				webSearchEndpointSetting, settings.Endpoint))
		case parsed.RawQuery != "" || parsed.Fragment != "" || parsed.User != nil:
			problems.invalid(webSearchEndpointSetting, fmt.Errorf("%s=%q carries a user, a query or a fragment",
				webSearchEndpointSetting, settings.Endpoint))
		case parsed.Scheme == "http" && settings.KeyFile != "" && !embed.ClusterLocalHost(parsed.Hostname()):
			problems.invalid(webSearchEndpointSetting, fmt.Errorf("%s=%q is http to a host outside the cluster, which would carry the key that %s names in clear text: "+
				"use https, or http to localhost, a loopback address or a cluster Service (*.svc, *.cluster.local)",
				webSearchEndpointSetting, settings.Endpoint, webSearchKeyFileSetting))
		}
	}
	return settings
}

func webSearchNoKey(context.Context) (string, error) {
	return "", errors.New("the search provider's key is read at startup")
}

func newWebSearch(settings webSearchSettings, model agentloop.Model) (websearch.Provider, error) {
	if settings.Kind == "" {
		slog.Warn("dispatch: no web search configured, so the command bar cannot search the web", "setting", webSearchKindSetting)
		return nil, nil
	}
	cfg := websearch.Config{Kind: settings.Kind, Endpoint: settings.Endpoint, Model: model}
	if keyFile := settings.KeyFile; keyFile != "" {
		cfg.Key = func(context.Context) (string, error) {
			key, err := os.ReadFile(keyFile)
			if err != nil {
				return "", fmt.Errorf("read the search provider's key file: %w", err)
			}
			return strings.TrimSpace(string(key)), nil
		}
	}
	provider, err := websearch.New(cfg)
	if err != nil {
		return nil, fmt.Errorf("the command bar's web search: %w", err)
	}
	slog.Info("dispatch: searches the web for the command bar", "kind", settings.Kind)
	return provider, nil
}
