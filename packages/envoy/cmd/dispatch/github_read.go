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
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

var (
	errContentsWithoutWindow = errors.New(mergeWindowContentsProfileSetting + " requires a configured merge window")
	errReadOnlyMergeBot      = errors.New("the merge bot must be off for a broker-backed read-only merge window")
	errReadOnlyCIGate        = errors.New("the merge window's GitHub labels need a writer; leave DISPATCH_MERGE_WINDOW_CI_GATE unset with the read-only broker reader")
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
	// Where each reader setting that is set is itself refused, removing them all is a repair, and
	// a check that only a reader needs would then name a setting that the repair clears.
	readerStands := profile != "" ||
		repo != "" && !problems.has(gitHubReadRepositorySetting) ||
		service != "" && !problems.has(gitHubReadServiceSetting)
	if !readerStands {
		noWindow := boot.NATSDisabled || len(boot.MergeWindowRepos) == 0 && !problems.has("DISPATCH_MERGE_WINDOW_REPOS")
		if noWindow && contentsProfile != "" {
			problems.invalid(mergeWindowContentsProfileSetting, errContentsWithoutWindow)
		}
		return
	}
	if len(boot.MergeWindowRepos) > 0 && !problems.has("DISPATCH_MERGE_WINDOW_REPOS") {
		for _, windowRepo := range boot.MergeWindowRepos {
			owner, name, _ := strings.Cut(windowRepo, "/")
			if !problems.has(gitHubReadRepositorySetting, "DISPATCH_MERGE_WINDOW_REPOS") && !target.Matches(owner, name) {
				problems.invalid("DISPATCH_MERGE_WINDOW_REPOS", errors.New("DISPATCH_MERGE_WINDOW_REPOS must name only the repository the broker-backed GitHub reader may read"))
			}
			if !problems.has("DISPATCH_MERGE_BOT_MODES") && boot.MergeBotModes.Of(windowRepo) != mergebot.ModeOff {
				problems.invalid("DISPATCH_MERGE_BOT_MODES", errReadOnlyMergeBot)
			}
		}
		if len(boot.MergeWindowCIGate) > 0 {
			problems.invalid("DISPATCH_MERGE_WINDOW_CI_GATE", errReadOnlyCIGate)
		}
	}
	switch {
	case !problems.has("DISPATCH_MERGE_WINDOW_REPOS") && len(boot.MergeWindowRepos) == 0 && contentsProfile != "":
		problems.invalid(mergeWindowContentsProfileSetting, errContentsWithoutWindow)
	case contentsProfile != "" && contentsProfile == profile:
		problems.invalid(mergeWindowContentsProfileSetting, fmt.Errorf("%s must differ from %s", mergeWindowContentsProfileSetting, gitHubReadProfileSetting))
	case !problems.has("DISPATCH_MERGE_WINDOW_REPOS") && len(boot.MergeWindowRepos) > 0 && contentsProfile == "":
		problems.add(mergeWindowContentsProfileSetting, "required", fmt.Errorf("%s must name a separate Contents-read profile for the broker-backed merge window", mergeWindowContentsProfileSetting))
	}
	if problems.stop() {
		return
	}
	collectRefusedReadOnlyWindow(env, boot, problems, repo, contentsProfile)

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

	// boot.AgentSecretsTokenFile is empty beside a refused or absent address, and the reader needs the file either way.
	identity := cipherclient.ProjectedToken{Path: strings.TrimSpace(env.get(cipher.TokenFileSetting)), Setting: cipher.TokenFileSetting}
	if problems.has(
		gitHubReadProfileSetting, gitHubReadRepositorySetting, gitHubReadServiceSetting, mergeWindowContentsProfileSetting,
		"DISPATCH_MERGE_WINDOW_REPOS", "DISPATCH_MERGE_BOT_MODES", "DISPATCH_MERGE_WINDOW_CI_GATE",
		brokerURLSetting, cipher.TokenFileSetting, githubAPIBaseSetting,
	) {
		if problems.has(cipher.TokenFileSetting) {
			return
		}
		if identity.Path == "" {
			problems.add(cipher.TokenFileSetting, "required", fmt.Errorf("%s is required for broker-backed GitHub comparison reads", cipher.TokenFileSetting))
		} else if _, _, err := identity.ReadPodIdentity(context.Background()); err != nil {
			problems.invalid(cipher.TokenFileSetting, readerTokenRefusal(err))
		}
		return
	}

	source, err := brokertokens.NewRepositoryReader(boot.AgentSecretsURL, identity, service, profile, target)
	if err != nil {
		problems.invalid(cipher.TokenFileSetting, readerTokenRefusal(err))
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

func readerTokenRefusal(err error) error {
	return fmt.Errorf("configure the broker-backed GitHub comparison reader: %w", err)
}

func collectRefusedReadOnlyWindow(env settingValues, boot *bootConfig, problems *settingProblems, repo, contentsProfile string) {
	if !problems.has("DISPATCH_MERGE_WINDOW_REPOS") {
		return
	}
	if !problems.has("DISPATCH_MERGE_BOT_MODES") {
		modes, err := mergebot.CheckModes(env.get("DISPATCH_MERGE_BOT_MODES"))
		if err == nil {
			for name := range modes {
				if modes.Of(name) != mergebot.ModeOff {
					problems.invalid("DISPATCH_MERGE_BOT_MODES", errReadOnlyMergeBot)
					break
				}
			}
		}
	}
	if !problems.has("DISPATCH_MERGE_WINDOW_CI_GATE") && strings.TrimSpace(env.get("DISPATCH_MERGE_WINDOW_CI_GATE")) != "" {
		problems.invalid("DISPATCH_MERGE_WINDOW_CI_GATE", errReadOnlyCIGate)
	}
	var permitted []string
	if !boot.NATSDisabled {
		if problems.has(gitHubReadRepositorySetting) {
			return
		}
		if conflicts.CheckRepo(repo) == nil {
			permitted = []string{strings.ToLower(repo)}
		}
		collectMergeWindowMembership(env, permitted, problems)
	}
	if len(permitted) == 0 && contentsProfile != "" && !problems.has(mergeWindowContentsProfileSetting) {
		problems.invalid(mergeWindowContentsProfileSetting, errContentsWithoutWindow)
	}
}

func collectMergeWindowMembership(env settingValues, repos []string, problems *settingProblems) {
	if !problems.has("DISPATCH_MERGE_WINDOW_QUEUE_CAPS") {
		_, err := mergeWindowQueueCaps(env, repos)
		problems.invalid("DISPATCH_MERGE_WINDOW_QUEUE_CAPS", err)
	}
	if !problems.has("DISPATCH_MERGE_BOT_MODES") {
		_, err := mergeBotModes(env, repos)
		problems.invalid("DISPATCH_MERGE_BOT_MODES", err)
	}
	if !problems.has("DISPATCH_MERGE_BOT_GROUP_SIZES") {
		_, err := mergeBotGroupSizes(env, repos, nil)
		problems.invalid("DISPATCH_MERGE_BOT_GROUP_SIZES", err)
	}
	if !problems.has("DISPATCH_MERGE_BOT_STACKS") {
		_, err := mergeBotStacks(env, repos)
		problems.invalid("DISPATCH_MERGE_BOT_STACKS", err)
	}
	if !problems.has("DISPATCH_MERGE_WINDOW_CI_GATE") {
		_, err := mergeWindowCIGate(env, repos)
		problems.invalid("DISPATCH_MERGE_WINDOW_CI_GATE", err)
	}
	if !problems.has("DISPATCH_MERGE_WINDOW_APPROVAL_CHECK", "DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID") {
		_, err := mergeWindowApprovalCheck(env, repos)
		problems.group("invalid", err, "DISPATCH_MERGE_WINDOW_APPROVAL_CHECK", "DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID")
	}
}
