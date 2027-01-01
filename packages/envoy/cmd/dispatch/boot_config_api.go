package main

type apiBootConfig struct {
	Writing writingSettings
}

func collectBootAPIFeatures(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	boot.Writing = resolveWritingSettings(env, problems)
	return boot
}
