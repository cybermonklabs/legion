package main

type redeliverBootConfig struct {
	RedeliveryHook string
}

func collectBootRedeliverFeatures(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	var err error
	boot.RedeliveryHook, err = redeliveryHook(env)
	problems.invalid("DISPATCH_REDELIVERY_HOOK", err)
	return boot
}
