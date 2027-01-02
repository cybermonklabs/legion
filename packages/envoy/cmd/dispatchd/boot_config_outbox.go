package main

type outboxBootConfig struct {
	OutboxLaneWindow int
}

func collectBootOutboxCore(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	var err error
	boot.OutboxLaneWindow, err = outboxLaneWindow(env)
	problems.invalid(outboxLaneWindowSetting, err)
	return boot
}
