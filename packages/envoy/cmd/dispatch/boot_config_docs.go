package main

type docsBootConfig struct {
	MaxDocConnections  int
	OpenDocumentsLimit int64
}

func collectBootDocsCore(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	maxDocConnections, _, err := integerSetting(env, "DISPATCH_MAX_DOC_CONNECTIONS")
	boot.MaxDocConnections = int(maxDocConnections)
	problems.invalid("DISPATCH_MAX_DOC_CONNECTIONS", err)
	boot.OpenDocumentsLimit, _, err = integerSetting(env, "DISPATCH_OPEN_DOCUMENTS_LIMIT")
	problems.invalid("DISPATCH_OPEN_DOCUMENTS_LIMIT", err)
	return boot
}
