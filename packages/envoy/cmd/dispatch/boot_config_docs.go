package main

type docsBootConfig struct {
	MaxDocConnections int
}

func collectBootDocsCore(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	maxDocConnections, _, err := integerSetting(env, "DISPATCH_MAX_DOC_CONNECTIONS")
	boot.MaxDocConnections = int(maxDocConnections)
	problems.invalid("DISPATCH_MAX_DOC_CONNECTIONS", err)
	return boot
}
