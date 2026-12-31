package main

type goingBootConfig struct {
	Decision decisionConfig
}

func collectBootGoingFeatures(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	boot.Decision = resolveDecisionModel(env, problems)
	return boot
}
