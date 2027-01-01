package main

import "time"

type checksBootConfig struct {
	VerdictAppID              string
	CIRepairPassLimit         time.Duration
	ForwardMergeManualResults bool
}

func collectBootChecksFeatures(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	var err error
	boot.VerdictAppID, err = verdictAppID(env)
	problems.invalid("DISPATCH_VERDICT_APP_ID", err)
	boot.ForwardMergeManualResults, err = settingOn(env, "DISPATCH_FORWARD_MERGE_MANUAL_RESULTS")
	problems.invalid("DISPATCH_FORWARD_MERGE_MANUAL_RESULTS", err)
	return boot
}
