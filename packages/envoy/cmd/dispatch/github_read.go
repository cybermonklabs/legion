package main

import (
	"errors"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/cipher"
)

const (
	gitHubReadProfileSetting    = "DISPATCH_GITHUB_READ_BROKER_PROFILE"
	gitHubReadRepositorySetting = "DISPATCH_GITHUB_READ_REPOSITORY"
	gitHubReadServiceSetting    = "DISPATCH_GITHUB_READ_BROKER_SERVICE"
)

func collectResultsGitHub(env settingValues, boot *bootConfig, problems *settingProblems) {
	if problems.stop() {
		return
	}
	profile := strings.TrimSpace(env.get(gitHubReadProfileSetting))
	repo := strings.TrimSpace(env.get(gitHubReadRepositorySetting))
	service := strings.TrimSpace(env.get(gitHubReadServiceSetting))
	if profile == "" && repo == "" && service == "" {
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
	if problems.has(gitHubReadProfileSetting, gitHubReadRepositorySetting, gitHubReadServiceSetting) {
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
	if problems.has(brokerURLSetting, cipher.TokenFileSetting, githubAPIBaseSetting) {
		return
	}

	identity := cipherclient.ProjectedToken{Path: boot.AgentSecretsTokenFile, Setting: cipher.TokenFileSetting}
	source, err := brokertokens.NewRepositoryReader(boot.AgentSecretsURL, identity, service, profile, target)
	if err != nil {
		problems.invalid(cipher.TokenFileSetting, fmt.Errorf("configure the broker-backed GitHub comparison reader: %w", err))
		return
	}
	boot.ResultsGitHubTokenSource = source
}
