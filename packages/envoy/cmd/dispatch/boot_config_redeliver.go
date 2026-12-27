package main

import "time"

type redeliverBootConfig struct {
	RedeliveryHook     string
	RedeliveryInterval time.Duration
}

func collectBootRedeliverInterval(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	problems.invalid("DISPATCH_TEST_REDELIVERY_INTERVAL", testHookDuration(env, "DISPATCH_TEST_REDELIVERY_INTERVAL", boot.TestHooksEnabled, &boot.RedeliveryInterval))
	return boot
}

func collectBootRedeliverFeatures(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	var err error
	boot.RedeliveryHook, err = redeliveryHook(env)
	problems.invalid("DISPATCH_REDELIVERY_HOOK", err)
	return boot
}
