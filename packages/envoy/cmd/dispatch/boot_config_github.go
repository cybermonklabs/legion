package main

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/routes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/redact"
	"github.com/cybermonklabs/legion/packages/envoy/internal/weborigin"
)

type githubBootConfig struct {
	GitHubAPIBase            string
	ResultsGitHubTokenSource githubapp.RepositoryTokenSource
	ResultsGitHubRepository  string
	GitHubLink               routes.GitHubLink
}

func collectBootGitHubAPIBase(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	boot.GitHubAPIBase = strings.TrimSpace(env.get("DISPATCH_GITHUB_API_BASE"))
	if boot.GitHubAPIBase != "" {
		problems.invalid("DISPATCH_GITHUB_API_BASE", gitHubAPIBaseRefusal(boot.GitHubAPIBase))
	}
	return boot
}

func collectBootGitHubLink(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	boot.GitHubLink = readGitHubLink(env, problems)
	return boot
}

func gitHubAPIBaseRefusal(raw string) error {
	if err := credentialURLRefusal("DISPATCH_GITHUB_API_BASE", "the GitHub API's base URL", raw); err != nil {
		return err
	}
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return fmt.Errorf("DISPATCH_GITHUB_API_BASE=%q (expected an absolute http(s) URL with a host)", redact.URL(raw))
	}
	return nil
}

const defaultGitHubWebOrigin = "https://github.com"

func readGitHubLink(env settingValues, problems *settingProblems) routes.GitHubLink {
	link := routes.GitHubLink{
		ClientID:     strings.TrimSpace(env.get("DISPATCH_APP_CLIENT_ID")),
		ClientSecret: strings.TrimSpace(env.get("DISPATCH_GITHUB_LINK_CLIENT_SECRET")),
		WebOrigin:    defaultGitHubWebOrigin,
		CallbackURL:  strings.TrimSpace(env.get("DISPATCH_GITHUB_LINK_CALLBACK_URL")),
	}
	if raw := strings.TrimSpace(env.get("DISPATCH_GITHUB_WEB_ORIGIN")); raw != "" {
		if origin, err := weborigin.Parse(raw); err != nil {
			problems.invalid("DISPATCH_GITHUB_WEB_ORIGIN", fmt.Errorf("DISPATCH_GITHUB_WEB_ORIGIN: %w", err))
		} else {
			link.WebOrigin = origin.String()
		}
	}
	if link.CallbackURL != "" {
		if err := gitHubLinkCallbackRefusal(link.CallbackURL); err != nil {
			problems.invalid("DISPATCH_GITHUB_LINK_CALLBACK_URL", err)
			link.CallbackURL = ""
		}
	}
	return link
}

func gitHubLinkCallbackRefusal(raw string) error {
	const setting = "DISPATCH_GITHUB_LINK_CALLBACK_URL"
	if err := credentialURLRefusal(setting, "the GitHub App's callback", raw); err != nil {
		return err
	}
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return fmt.Errorf("%s=%q (expected an absolute http(s) URL, the callback the GitHub App registers)", setting, redact.URL(raw))
	}
	return nil
}
