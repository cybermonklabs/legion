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

// collectResultsGitHub reads the broker-backed GitHub comparison reader: its profile, repository
// and service, which are set together (setTogether), then the broker it reads through.
func collectResultsGitHub(env settingValues, boot *bootConfig, problems *settingProblems) {
	if problems.stop() {
		return
	}
	profile := strings.TrimSpace(env.get(gitHubReadProfileSetting))
	repo := strings.TrimSpace(env.get(gitHubReadRepositorySetting))
	service := strings.TrimSpace(env.get(gitHubReadServiceSetting))
	var target cipherclient.GitHubRepositoryTarget
	var repoErr, serviceErr error
	if repo != "" {
		var err error
		if target, err = cipherclient.NewGitHubRepositoryTarget(repo); err != nil {
			repoErr = fmt.Errorf("%s: invalid GitHub comparison repository: %w", gitHubReadRepositorySetting, err)
			problems.invalid(gitHubReadRepositorySetting, repoErr)
		}
	}
	if service != "" && !record.ValidService(service) {
		serviceErr = fmt.Errorf("%s: %w", gitHubReadServiceSetting, cipherclient.ErrInvalidPodService)
		problems.invalid(gitHubReadServiceSetting, serviceErr)
	}
	problems.setTogether([]togetherMember{
		{gitHubReadProfileSetting, profile != "", profile != ""},
		{gitHubReadRepositorySetting, repo != "", repo != "" && repoErr == nil},
		{gitHubReadServiceSetting, service != "", service != "" && serviceErr == nil},
	}, false, func(unset []string) error {
		return fmt.Errorf("%s %s required for broker-backed GitHub comparison reads", strings.Join(unset, " and "), pluralIs(len(unset)))
	})
	if profile == "" || repo == "" || service == "" || problems.has(gitHubReadProfileSetting, gitHubReadRepositorySetting, gitHubReadServiceSetting) {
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
