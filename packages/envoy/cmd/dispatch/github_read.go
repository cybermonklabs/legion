package main

import (
	"errors"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/cipher"
)

const (
	gitHubReadProfileSetting    = "DISPATCH_GITHUB_READ_BROKER_PROFILE"
	gitHubReadRepositorySetting = "DISPATCH_GITHUB_READ_REPOSITORY"
	gitHubReadServiceSetting    = "DISPATCH_GITHUB_READ_BROKER_SERVICE"
)

func configureResultsGitHub(env settingValues, boot *bootConfig) error {
	profile := strings.TrimSpace(env.get(gitHubReadProfileSetting))
	repo := strings.TrimSpace(env.get(gitHubReadRepositorySetting))
	service := strings.TrimSpace(env.get(gitHubReadServiceSetting))
	if profile == "" && repo == "" && service == "" {
		return nil
	}
	for _, setting := range []struct{ name, value string }{
		{gitHubReadProfileSetting, profile}, {gitHubReadRepositorySetting, repo}, {gitHubReadServiceSetting, service},
	} {
		if setting.value == "" {
			return fmt.Errorf("%s is required for broker-backed GitHub comparison reads", setting.name)
		}
	}
	if !cipherclient.TrustedBrokerURL(boot.AgentSecretsURL) {
		return errors.New("broker-backed GitHub comparison reads require DISPATCH_AGENT_SECRETS_URL to name an https URL, or http on a loopback host")
	}
	if boot.GitHubAPIBase != "" && !cipherclient.TrustedBrokerURL(boot.GitHubAPIBase) {
		return errors.New("broker-backed GitHub comparison reads require DISPATCH_GITHUB_API_BASE to name an https URL, or http on a loopback host")
	}
	identity := cipherclient.ProjectedToken{Path: boot.AgentSecretsTokenFile, Setting: cipher.TokenFileSetting}
	source, err := brokertokens.NewRepositoryReader(boot.AgentSecretsURL, identity, service, profile, repo)
	if errors.Is(err, brokertokens.ErrInvalidRepositoryTarget) {
		return fmt.Errorf("%s: %w", gitHubReadRepositorySetting, err)
	}
	if errors.Is(err, cipherclient.ErrInvalidPodService) {
		return fmt.Errorf("%s: %w", gitHubReadServiceSetting, err)
	}
	if err != nil {
		return fmt.Errorf("configure the broker-backed GitHub comparison reader: %w", err)
	}
	boot.ResultsGitHubTokenSource = source
	return nil
}
