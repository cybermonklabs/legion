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

type gitHubReadRequest struct {
	profile, repository, service string
}

func readGitHubReadRequest(env settingValues) gitHubReadRequest {
	return gitHubReadRequest{
		profile:    strings.TrimSpace(env.get(gitHubReadProfileSetting)),
		repository: strings.TrimSpace(env.get(gitHubReadRepositorySetting)),
		service:    strings.TrimSpace(env.get(gitHubReadServiceSetting)),
	}
}

// gitHubReadRequested reads every member, never stopping at the first unset one:
// the three decide together whether a read is requested, so a judgment that asks
// is open while any of them is refused.
func gitHubReadRequested(env settingValues) bool {
	requested := true
	for _, name := range []string{gitHubReadProfileSetting, gitHubReadRepositorySetting, gitHubReadServiceSetting} {
		if strings.TrimSpace(env.get(name)) == "" {
			requested = false
		}
	}
	return requested
}

func collectResultsGitHub(env settingValues, problems *settingProblems) {
	problems.judge(env, gitHubReadProfileSetting, "invalid", func(view settingValues) error {
		view.get(gitHubReadProfileSetting)
		return nil
	})
	problems.judge(env, gitHubReadRepositorySetting, "invalid", func(view settingValues) error {
		repo := strings.TrimSpace(view.get(gitHubReadRepositorySetting))
		if repo != "" {
			if _, err := cipherclient.NewGitHubRepositoryTarget(repo); err != nil {
				return fmt.Errorf("%s: invalid GitHub comparison repository: %w", gitHubReadRepositorySetting, err)
			}
		}
		return nil
	})
	problems.judge(env, gitHubReadServiceSetting, "invalid", func(view settingValues) error {
		service := strings.TrimSpace(view.get(gitHubReadServiceSetting))
		if service != "" && !record.ValidService(service) {
			return fmt.Errorf("%s: %w", gitHubReadServiceSetting, cipherclient.ErrInvalidPodService)
		}
		return nil
	})
	reader := problems.setTogether([]togetherMember{
		newTogetherMember(gitHubReadProfileSetting, strings.TrimSpace(env.get(gitHubReadProfileSetting)) != ""),
		newTogetherMember(gitHubReadRepositorySetting, strings.TrimSpace(env.get(gitHubReadRepositorySetting)) != ""),
		newTogetherMember(gitHubReadServiceSetting, strings.TrimSpace(env.get(gitHubReadServiceSetting)) != ""),
	}, nil, func(unset []string) error {
		return fmt.Errorf("%s %s required for broker-backed GitHub comparison reads", strings.Join(unset, " and "), pluralIs(len(unset)))
	})
	const brokerURLSetting = "DISPATCH_AGENT_SECRETS_URL"
	const githubAPIBaseSetting = "DISPATCH_GITHUB_API_BASE"
	brokerErr := errors.New("broker-backed GitHub comparison reads require DISPATCH_AGENT_SECRETS_URL to name an https URL, or http on a loopback host")
	problems.setTogether([]togetherMember{newTogetherMember(brokerURLSetting, strings.TrimSpace(env.get(brokerURLSetting)) != "")}, func(accepted func(string) bool) bool {
		return reader.whole && accepted(gitHubReadProfileSetting) && accepted(gitHubReadRepositorySetting) && accepted(gitHubReadServiceSetting)
	}, func([]string) error { return brokerErr })
	problems.judge(env, brokerURLSetting, "invalid", func(view settingValues) error {
		broker := strings.TrimSpace(view.get(brokerURLSetting))
		if broker == "" || cipherclient.TrustedBrokerURL(broker) {
			return nil
		}
		if gitHubReadRequested(view) {
			return brokerErr
		}
		return nil
	})
	problems.judge(env, githubAPIBaseSetting, "invalid", func(view settingValues) error {
		base := strings.TrimSpace(view.get(githubAPIBaseSetting))
		if base == "" || cipherclient.TrustedBrokerURL(base) || !gitHubReadRequested(view) {
			return nil
		}
		return errors.New("broker-backed GitHub comparison reads require DISPATCH_GITHUB_API_BASE to name an https URL, or http on a loopback host")
	})
	problems.constructor(env, cipher.TokenFileSetting, func(view settingValues) func(*bootConfig) error {
		requested := gitHubReadRequested(view)
		broker := strings.TrimSuffix(strings.TrimSpace(view.get(brokerURLSetting)), "/")
		tokenFile := strings.TrimSpace(view.get(cipher.TokenFileSetting))
		view.get(githubAPIBaseSetting)
		if !requested || broker == "" || tokenFile == "" {
			return nil
		}
		request := readGitHubReadRequest(view)
		return func(boot *bootConfig) error {
			target, err := cipherclient.NewGitHubRepositoryTarget(request.repository)
			if err != nil {
				return fmt.Errorf("configure the broker-backed GitHub comparison reader: %w", err)
			}
			identity := cipherclient.ProjectedToken{Path: tokenFile, Setting: cipher.TokenFileSetting}
			source, err := brokertokens.NewRepositoryReader(broker, identity, request.service, request.profile, target)
			if err != nil {
				return fmt.Errorf("configure the broker-backed GitHub comparison reader: %w", err)
			}
			boot.ResultsGitHubTokenSource = source
			return nil
		}
	})
}
