package main

import "github.com/sjawhar/envoy/internal/dispatch/reposettings"

type checksBootConfig struct {
	VerdictAppID       string
	CIReconcileAtStart bool
	RepositorySettings reposettings.Settings
}

func collectBootChecksFeatures(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	var err error
	boot.VerdictAppID, err = verdictAppID(env)
	problems.invalid("DISPATCH_VERDICT_APP_ID", err)
	boot.RepositorySettings, err = repositorySettings(env)
	problems.invalid("DISPATCH_REPOSITORY_SETTINGS", err)
	return boot
}
