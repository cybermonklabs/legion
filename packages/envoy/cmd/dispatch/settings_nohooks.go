//go:build !testhooks

package main

import "github.com/sjawhar/envoy/internal/dispatch/routes"

func refusedTestSettings(names []string) []string { return names }

type bootTestSettings struct{}

func collectBootTestSettings(_ settingValues, boot bootConfig, _ *settingProblems) bootConfig {
	return boot
}

func aroundRUMConfig(_ settingValues, _ bool, config *routes.RUMConfig) (*routes.RUMConfig, error) {
	return config, nil
}

func brokerIAMURL(settingValues, bool, *settingProblems) (string, bool) { return "", true }

func mlflowIAMURL(settingValues, bool, *settingProblems) (string, bool) { return "", true }
