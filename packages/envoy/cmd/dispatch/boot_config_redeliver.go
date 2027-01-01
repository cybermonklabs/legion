package main

import "time"

type redeliverBootConfig struct {
	RedeliveryHook     string
	RedeliveryInterval time.Duration
}

func collectBootRedeliverFeatures(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	var err error
	boot.RedeliveryHook, err = redeliveryHook(env)
	problems.invalid("DISPATCH_REDELIVERY_HOOK", err)
	return boot
}
