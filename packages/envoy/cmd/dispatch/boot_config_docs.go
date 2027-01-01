package main

type docsBootConfig struct {
	// kept for one release: decisions-step
	HoldDecisionsStep bool
	MaxLiveRooms      int
	MaxDocConnections int
}

func collectBootDocsCore(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	boot.HoldDecisionsStep = true
	maxLiveRooms, _, err := integerSetting(env, "DISPATCH_MAX_LIVE_ROOMS")
	boot.MaxLiveRooms = int(maxLiveRooms)
	problems.invalid("DISPATCH_MAX_LIVE_ROOMS", err)
	maxDocConnections, _, err := integerSetting(env, "DISPATCH_MAX_DOC_CONNECTIONS")
	boot.MaxDocConnections = int(maxDocConnections)
	problems.invalid("DISPATCH_MAX_DOC_CONNECTIONS", err)
	return boot
}
