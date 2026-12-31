package main

type goingBootConfig struct {
	Decision  decisionConfig
	WebSearch webSearchSettings
}

func collectBootGoingFeatures(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	boot.Decision = resolveDecisionModel(env, problems)
	boot.WebSearch = readWebSearch(env, problems)
	return boot
}
