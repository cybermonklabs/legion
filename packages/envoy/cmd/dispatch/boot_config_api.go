package main

import "github.com/sjawhar/envoy/internal/dispatch/api"

type apiBootConfig struct {
	Writing     writingSettings
	Experiments api.ExperimentSettings
}

func collectBootAPIFeatures(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	boot.Writing = resolveWritingSettings(env, problems)
	return boot
}

func collectBootAPIExperiments(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	boot.Experiments = experimentSettings(env, problems)
	return boot
}
