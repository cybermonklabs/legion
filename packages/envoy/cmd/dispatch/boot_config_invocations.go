package main

type invocationsBootConfig struct {
	InvocationsDeclared bool
}

func collectBootInvocationsFeatures(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	var err error
	boot.InvocationsDeclared, err = strictOnOffSetting(env, "DISPATCH_INVOCATIONS")
	problems.invalid("DISPATCH_INVOCATIONS", err)
	return boot
}
