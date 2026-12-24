package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/githubrateevents"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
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
