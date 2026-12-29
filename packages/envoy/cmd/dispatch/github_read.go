package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func collectResultsGitHub(env settingValues, boot *bootConfig, problems *settingProblems) {
	if problems.stop() {
		return
	}
	profile := strings.TrimSpace(env.get(gitHubReadProfileSetting))
	repo := strings.TrimSpace(env.get(gitHubReadRepositorySetting))
	service := strings.TrimSpace(env.get(gitHubReadServiceSetting))
	contentsProfile := strings.TrimSpace(env.get(mergeWindowContentsProfileSetting))
	if profile == "" && repo == "" && service == "" {
		if contentsProfile != "" {
			problems.invalid(mergeWindowContentsProfileSetting, fmt.Errorf("%s requires the broker-backed GitHub reader", mergeWindowContentsProfileSetting))
		}
		return
	}
	for _, setting := range []struct{ name, value string }{
		{gitHubReadProfileSetting, profile}, {gitHubReadRepositorySetting, repo}, {gitHubReadServiceSetting, service},
	} {
		if setting.value == "" {
			problems.add(setting.name, "required", fmt.Errorf("%s is required for broker-backed GitHub comparison reads", setting.name))
		}
	}
	var target cipherclient.GitHubRepositoryTarget
	if repo != "" {
		var err error
		target, err = cipherclient.NewGitHubRepositoryTarget(repo)
		if err != nil {
			problems.invalid(gitHubReadRepositorySetting, fmt.Errorf("%s: invalid GitHub comparison repository: %w", gitHubReadRepositorySetting, err))
		}
	}
	if service != "" && !record.ValidService(service) {
		problems.invalid(gitHubReadServiceSetting, fmt.Errorf("%s: %w", gitHubReadServiceSetting, cipherclient.ErrInvalidPodService))
	}
	if len(boot.MergeWindowRepos) > 0 && !problems.has("DISPATCH_MERGE_WINDOW_REPOS") {
		for _, windowRepo := range boot.MergeWindowRepos {
			owner, name, _ := strings.Cut(windowRepo, "/")
			if !problems.has(gitHubReadRepositorySetting, "DISPATCH_MERGE_WINDOW_REPOS") && !target.Matches(owner, name) {
				problems.invalid("DISPATCH_MERGE_WINDOW_REPOS", errors.New("DISPATCH_MERGE_WINDOW_REPOS must name only the repository the broker-backed GitHub reader may read"))
			}
			if !problems.has("DISPATCH_MERGE_BOT_MODES") && boot.MergeBotModes.Of(windowRepo) != mergebot.ModeOff {
				problems.invalid("DISPATCH_MERGE_BOT_MODES", errors.New("the merge bot must be off for a broker-backed read-only merge window"))
			}
		}
		if len(boot.MergeWindowCIGate) > 0 {
			problems.invalid("DISPATCH_MERGE_WINDOW_CI_GATE", errors.New("the merge window's GitHub labels need a writer; leave DISPATCH_MERGE_WINDOW_CI_GATE unset with the read-only broker reader"))
		}
		switch {
		case contentsProfile == "":
			problems.add(mergeWindowContentsProfileSetting, "required", fmt.Errorf("%s must name a separate Contents-read profile for the broker-backed merge window", mergeWindowContentsProfileSetting))
		case contentsProfile == profile:
			problems.invalid(mergeWindowContentsProfileSetting, fmt.Errorf("%s must differ from %s", mergeWindowContentsProfileSetting, gitHubReadProfileSetting))
		}
	}
	if len(boot.MergeWindowRepos) == 0 && contentsProfile != "" {
		switch {
		case !problems.has("DISPATCH_MERGE_WINDOW_REPOS"):
			problems.invalid(mergeWindowContentsProfileSetting, fmt.Errorf("%s requires a configured merge window", mergeWindowContentsProfileSetting))
		case contentsProfile == profile:
			problems.invalid(mergeWindowContentsProfileSetting, fmt.Errorf("%s must differ from %s", mergeWindowContentsProfileSetting, gitHubReadProfileSetting))
		}
	}
	if problems.stop() {
		return
	}

	const brokerURLSetting = "DISPATCH_AGENT_SECRETS_URL"
	const githubAPIBaseSetting = "DISPATCH_GITHUB_API_BASE"
	if !problems.has(brokerURLSetting) && !cipherclient.TrustedBrokerURL(boot.AgentSecretsURL) {
		err := errors.New("broker-backed GitHub comparison reads require DISPATCH_AGENT_SECRETS_URL to name an https URL, or http on a loopback host")
		if boot.AgentSecretsURL == "" {
			problems.add(brokerURLSetting, "required", err)
		} else {
			problems.invalid(brokerURLSetting, err)
		}
	}
	if !problems.has(githubAPIBaseSetting) && boot.GitHubAPIBase != "" && !cipherclient.TrustedBrokerURL(boot.GitHubAPIBase) {
		problems.invalid(githubAPIBaseSetting, errors.New("broker-backed GitHub comparison reads require DISPATCH_GITHUB_API_BASE to name an https URL, or http on a loopback host"))
	}
	if problems.stop() {
		return
	}

	identity := cipherclient.ProjectedToken{Path: boot.AgentSecretsTokenFile, Setting: cipher.TokenFileSetting}
	if !problems.firstOnly && identity.Path != "" && !problems.has(cipher.TokenFileSetting) {
		if _, _, err := identity.ReadPodIdentity(context.Background()); err != nil {
			problems.invalid(cipher.TokenFileSetting, fmt.Errorf("configure the broker-backed GitHub comparison reader: %w", err))
		}
	}
	if problems.has(
		gitHubReadProfileSetting, gitHubReadRepositorySetting, gitHubReadServiceSetting, mergeWindowContentsProfileSetting,
		"DISPATCH_MERGE_WINDOW_REPOS", "DISPATCH_MERGE_BOT_MODES", "DISPATCH_MERGE_WINDOW_CI_GATE",
		brokerURLSetting, cipher.TokenFileSetting, githubAPIBaseSetting,
	) {
		return
	}

	source, err := brokertokens.NewRepositoryReader(boot.AgentSecretsURL, identity, service, profile, target)
	if err != nil {
		problems.invalid(cipher.TokenFileSetting, fmt.Errorf("configure the broker-backed GitHub comparison reader: %w", err))
		return
	}
	if contentsProfile != "" {
		contents, err := brokertokens.NewRepositoryReader(boot.AgentSecretsURL, identity, service, contentsProfile, target)
		if err != nil {
			problems.invalid(cipher.TokenFileSetting, fmt.Errorf("configure the conflict worker's broker credentials: %w", err))
			return
		}
		boot.MergeWindowContentsTokens = contents
	}
	boot.ResultsGitHubTokenSource = source
	boot.ResultsGitHubRepository = strings.ToLower(repo)
}
