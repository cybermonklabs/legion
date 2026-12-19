package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
)

// githubBootConfig holds the github module's part of bootConfig.
type githubBootConfig struct {
	GitHubAPIBase string
	// GitHubLink is the GitHub account link's settings (readGitHubLink): the App's client id
	// (DISPATCH_APP_CLIENT_ID), its OAuth client secret (DISPATCH_GITHUB_LINK_CLIENT_SECRET),
	// the GitHub web origin (DISPATCH_GITHUB_WEB_ORIGIN) and the one callback the App registers
	// (DISPATCH_GITHUB_LINK_CALLBACK_URL), passed to the router (routes.AppContextOptions.GitHubLink).
	GitHubLink routes.GitHubLink
	// RateReadingBeforeReset sets how early the GitHub rate reading aims before a reset.
	// Zero keeps githubrate.BeforeReset; only DISPATCH_TEST_RATE_READING_BEFORE_RESET, under the
	// test hooks, sets it.
	RateReadingBeforeReset time.Duration
}

func resolveBootGitHubAPIBase(env settingValues, boot bootConfig) (bootConfig, error) {
	boot.GitHubAPIBase = strings.TrimSpace(env.get("DISPATCH_GITHUB_API_BASE"))
	if boot.GitHubAPIBase != "" {
		if err := gitHubAPIBaseRefusal(boot.GitHubAPIBase); err != nil {
			return bootConfig{}, err
		}
	}
	return boot, nil
}

func resolveBootGitHubLink(env settingValues, boot bootConfig) (bootConfig, error) {
	var err error
	if boot.GitHubLink, err = readGitHubLink(env); err != nil {
		return bootConfig{}, err
	}
	return boot, nil
}

func resolveBootGitHubTestSettings(env settingValues, boot bootConfig) (bootConfig, error) {
	if boot.RateReadingBeforeReset > githubrate.LastMinute {
		return bootConfig{}, fmt.Errorf("DISPATCH_TEST_RATE_READING_BEFORE_RESET=%q (expected at most %s, the last-minute reading window)",
			strings.TrimSpace(env.get("DISPATCH_TEST_RATE_READING_BEFORE_RESET")), githubrate.LastMinute)
	}
	return boot, nil
}

func fillGitHubDepsInput(boot bootConfig, input *api.GitHubDepsInput) {
	input.GitHubAPIBase = boot.GitHubAPIBase
}
