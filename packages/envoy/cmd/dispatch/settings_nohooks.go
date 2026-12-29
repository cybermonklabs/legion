//go:build !testhooks

package main

import "net/url"

const testSettingsTaken = false

type bootTestSettings struct{}

func collectBootTestSettings(_ settingValues, boot bootConfig, _ *settingProblems) bootConfig {
	return boot
}

func rumIntakeOverride(settingValues, bool) (url.URL, error) { return url.URL{}, nil }

func brokerIAMURL(settingValues, bool, *settingProblems) (string, bool) { return "", true }
