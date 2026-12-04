package main

import (
	"errors"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/principal"
	"github.com/sjawhar/envoy/pgdsn"
)

func resolveBootCore(env settingValues) (bootConfig, error) {
	if err := refuseRemovedSettings(env); err != nil {
		return bootConfig{}, err
	}
	boot := bootConfig{
		DatabaseURL:           strings.TrimSpace(env.get("DATABASE_URL")),
		ProjectOwnerFallback:  strings.TrimSpace(env.get("DISPATCH_PROJECT_OWNER_FALLBACK")),
		NewIssueLabel:         strings.TrimSpace(env.get("DISPATCH_NEW_ISSUE_LABEL")),
		NewIssueSession:       strings.TrimSpace(env.get("DISPATCH_NEW_ISSUE_SESSION")),
		SpecRoots:             specRootsSetting(env),
		GitHubAPIBase:         strings.TrimSpace(env.get("DISPATCH_GITHUB_API_BASE")),
		SignInIssuer:          strings.TrimSpace(env.get("DISPATCH_SIGNIN_ISSUER")),
		SignInClientID:        strings.TrimSpace(env.get("DISPATCH_SIGNIN_CLIENT_ID")),
		SignInClientSecret:    strings.TrimSpace(env.get("DISPATCH_SIGNIN_CLIENT_SECRET")),
		SignInGroup:           strings.TrimSpace(env.get("DISPATCH_SIGNIN_GROUP")),
		SignInDomain:          strings.TrimSpace(env.get("DISPATCH_SIGNIN_DOMAIN")),
		NATSDisabled:          env.get("DISPATCH_NATS_DISABLED") == "1",
		TestHooksEnabled:      env.get("DISPATCH_TEST_HOOKS") == "1",
		WebDist:               env.get("DISPATCH_WEB_DIST"),
		FileStoreBucket:       strings.TrimSpace(env.get("DISPATCH_FILE_STORE_BUCKET")),
		DevSignInSharedKey:    env.get("DISPATCH_DEV_SIGNIN_SHARED_KEY"),
		InsecureCookie:        env.get("DISPATCH_INSECURE_COOKIE") != "",
		EnvoyToken:            env.get("ENVOY_TOKEN"),
		EnvoyAccountTokenFile: strings.TrimSpace(env.get("ENVOY_ACCOUNT_TOKEN_FILE")),
		EnvoyGoogleAudience:   strings.TrimSpace(env.get("ENVOY_ACCOUNT_GOOGLE_AUDIENCE")),
	}
	if boot.DatabaseURL == "" {
		return bootConfig{}, errors.New("DATABASE_URL required")
	}
	// Before the dev sign-in fence parses it (loopbackDatabase), which would print part of a
	// password a refused DSN leaves in its host or in pgx's quote of it.
	if err := pgdsn.Refusal(store.DSNSetting, boot.DatabaseURL); err != nil {
		return bootConfig{}, err
	}
	if boot.GitHubAPIBase != "" {
		if err := gitHubAPIBaseRefusal(boot.GitHubAPIBase); err != nil {
			return bootConfig{}, err
		}
	}
	if fallback := boot.ProjectOwnerFallback; fallback != "" {
		if err := principal.CheckPersonLogin(fallback); err != nil {
			return bootConfig{}, fmt.Errorf("DISPATCH_PROJECT_OWNER_FALLBACK must be a lowercase email, the one a full member signed in with; got a value of %d characters", len(fallback))
		}
	}
	if boot.EnvoyAccountTokenFile != "" && boot.EnvoyGoogleAudience != "" {
		return bootConfig{}, errors.New("ENVOY_ACCOUNT_TOKEN_FILE and ENVOY_ACCOUNT_GOOGLE_AUDIENCE each name Dispatch's identity at the Envoy listener; set one of them")
	}
	agentTokens := env.get("DISPATCH_AGENT_TOKEN")
	if strings.TrimSpace(agentTokens) == "" {
		return bootConfig{}, errors.New("DISPATCH_AGENT_TOKEN required")
	}
	tokens, err := auth.ParseSharedAgentTokens(agentTokens)
	if err != nil {
		return bootConfig{}, fmt.Errorf("DISPATCH_AGENT_TOKEN %w", err)
	}
	boot.AgentTokens = tokens
	if setting := env.get("DISPATCH_SIGNING_KEY"); strings.TrimSpace(setting) != "" {
		if boot.SigningKey, err = auth.ParseSigningKeys(setting); err != nil {
			return bootConfig{}, fmt.Errorf("DISPATCH_SIGNING_KEY %w", err)
		}
	}
	boot.ListenAddr, boot.ListenSocket, err = resolveListen(env)
	if err != nil {
		return bootConfig{}, err
	}
	pprofAddr, err := pprofAddress(env)
	if err != nil {
		return bootConfig{}, err
	}
	boot.PprofAddr = pprofAddr
	if boot.MaxLiveRooms, err = positiveSetting(env, "DISPATCH_MAX_LIVE_ROOMS"); err != nil {
		return bootConfig{}, err
	}
	if boot.MaxDocConnections, err = positiveSetting(env, "DISPATCH_MAX_DOC_CONNECTIONS"); err != nil {
		return bootConfig{}, err
	}
	if boot.NATSReplicas, err = bus.ParseNATSReplicas(env.get(bus.ReplicasEnvVar)); err != nil {
		return bootConfig{}, err
	}
	if boot.StreamMaxBytes, err = bus.ParseStreamMaxBytes(env.get(bus.StreamMaxBytesEnvVar)); err != nil {
		return bootConfig{}, err
	}
	if boot.RoleHolderWindows, err = roleHolderWindows(env); err != nil {
		return bootConfig{}, err
	}
	if boot.APIV1End, err = apiV1End(env); err != nil {
		return bootConfig{}, err
	}
	if boot.SearchFillOff, err = searchFillOff(env); err != nil {
		return bootConfig{}, err
	}
	if boot.SearchHedgeAfter, err = searchHedgeAfter(env); err != nil {
		return bootConfig{}, err
	}
	return boot, nil
}
