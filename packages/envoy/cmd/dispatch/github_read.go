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
	profile := strings.TrimSpace(env.get(gitHubReadProfileSetting))
	repo := strings.TrimSpace(env.get(gitHubReadRepositorySetting))
	service := strings.TrimSpace(env.get(gitHubReadServiceSetting))
	var target cipherclient.GitHubRepositoryTarget
	if repo != "" {
		var err error
		if target, err = cipherclient.NewGitHubRepositoryTarget(repo); err != nil {
			problems.invalid(gitHubReadRepositorySetting, fmt.Errorf("%s: invalid GitHub comparison repository: %w", gitHubReadRepositorySetting, err))
		}
	}
	if service != "" && !record.ValidService(service) {
		problems.invalid(gitHubReadServiceSetting, fmt.Errorf("%s: %w", gitHubReadServiceSetting, cipherclient.ErrInvalidPodService))
	}
	reader := problems.setTogether([]togetherMember{
		member(gitHubReadProfileSetting, profile != ""),
		member(gitHubReadRepositorySetting, repo != ""),
		member(gitHubReadServiceSetting, service != ""),
	}, nil, func(unset []string) error {
		return fmt.Errorf("%s %s required for broker-backed GitHub comparison reads", strings.Join(unset, " and "), pluralIs(len(unset)))
	})
	bases := []string{gitHubReadProfileSetting, gitHubReadRepositorySetting, gitHubReadServiceSetting}
	enabled := func(accepted func(string) bool) bool {
		if !reader.whole {
			return false
		}
		for _, name := range bases {
			if !accepted(name) {
				return false
			}
		}
		return true
	}
	const brokerURLSetting = "DISPATCH_AGENT_SECRETS_URL"
	const githubAPIBaseSetting = "DISPATCH_GITHUB_API_BASE"
	brokerErr := errors.New("broker-backed GitHub comparison reads require DISPATCH_AGENT_SECRETS_URL to name an https URL, or http on a loopback host")
	problems.setTogether([]togetherMember{member(brokerURLSetting, boot.AgentSecretsURL != "")}, enabled, func([]string) error { return brokerErr })
	if !reader.whole {
		return
	}
	if boot.AgentSecretsURL != "" && !cipherclient.TrustedBrokerURL(boot.AgentSecretsURL) {
		problems.beside(brokerURLSetting, "invalid", brokerErr, bases...)
	}
	if boot.GitHubAPIBase != "" && !cipherclient.TrustedBrokerURL(boot.GitHubAPIBase) {
		problems.beside(githubAPIBaseSetting, "invalid", errors.New("broker-backed GitHub comparison reads require DISPATCH_GITHUB_API_BASE to name an https URL, or http on a loopback host"), bases...)
	}
	if boot.AgentSecretsURL == "" || boot.AgentSecretsTokenFile == "" || problems.has(brokerURLSetting, cipher.TokenFileSetting, githubAPIBaseSetting) {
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
