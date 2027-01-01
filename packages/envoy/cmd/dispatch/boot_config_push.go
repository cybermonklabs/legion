package main

type pushBootConfig struct {
	Push pushSettings
}

func collectBootPushFeatures(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	boot.Push = collectPushSettings(env, problems)
	return boot
}
