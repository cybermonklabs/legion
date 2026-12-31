package main

import "github.com/sjawhar/envoy/internal/contracts"

type checksBootConfig struct {
	VerdictAppID       string
	VerificationAppIDs []string
	CIReconcileAtStart bool
}

func collectBootChecksFeatures(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	var err error
	boot.VerdictAppID, err = verdictAppID(env)
	problems.invalid("DISPATCH_VERDICT_APP_ID", err)
	boot.VerificationAppIDs, err = verificationAppIDs(env)
	problems.invalid(contracts.VerificationAppIDsSetting, err)
	return boot
}
