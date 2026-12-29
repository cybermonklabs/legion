package main

import (
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/githubrateevents"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/weborigin"
)

type githubBootConfig struct {
	GitHubAPIBase            string
	ResultsGitHubTokenSource githubapp.RepositoryTokenSource
	GitHubLink               routes.GitHubLink
	RateReadingBeforeReset   time.Duration
	GitHubRatePublishPeriod  time.Duration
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

func collectBootGitHubRatePeriods(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	problems.invalid("DISPATCH_TEST_RATE_READING_BEFORE_RESET", testHookDuration(env, "DISPATCH_TEST_RATE_READING_BEFORE_RESET", boot.TestHooksEnabled, &boot.RateReadingBeforeReset))
	problems.invalid("DISPATCH_TEST_GITHUB_RATE_PUBLISH_PERIOD", testHookDuration(env, "DISPATCH_TEST_GITHUB_RATE_PUBLISH_PERIOD", boot.TestHooksEnabled, &boot.GitHubRatePublishPeriod))
	return boot
}

func collectBootGitHubTestSettings(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	if boot.RateReadingBeforeReset > githubrate.LastMinute {
		problems.invalid("DISPATCH_TEST_RATE_READING_BEFORE_RESET", fmt.Errorf("DISPATCH_TEST_RATE_READING_BEFORE_RESET=%q (expected at most %s, the last-minute reading window)",
			strings.TrimSpace(env.get("DISPATCH_TEST_RATE_READING_BEFORE_RESET")), githubrate.LastMinute))
	}
	if boot.GitHubRatePublishPeriod > githubrateevents.Interval {
		const name = "DISPATCH_TEST_GITHUB_RATE_PUBLISH_PERIOD"
		problems.invalid(name, fmt.Errorf("%s=%q (expected at most %s)", name, env.get(name), githubrateevents.Interval))
	}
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
