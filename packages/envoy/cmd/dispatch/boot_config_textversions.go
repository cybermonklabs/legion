package main

type textversionsBootConfig struct {
	SearchFillOff         bool
	TextFillPauseBackends int
}

func collectBootTextversionsCore(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	var err error
	boot.SearchFillOff, err = fillOff(env, "DISPATCH_SEARCH_FILL")
	problems.invalid("DISPATCH_SEARCH_FILL", err)
	return boot
}
