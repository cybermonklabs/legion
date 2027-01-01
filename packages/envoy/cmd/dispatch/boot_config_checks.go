package main

import (
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/reposettings"
)

type checksBootConfig struct {
	VerdictAppID              string
	CIReconcileInterval       time.Duration
	CIReconcilePassDeadline   clock.Deadline
	CIRepairPassLimit         time.Duration
	RepositorySettings        reposettings.Settings
	ForwardMergeManualResults bool
}

func collectBootChecksFeatures(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	var err error
	boot.VerdictAppID, err = verdictAppID(env)
	problems.invalid("DISPATCH_VERDICT_APP_ID", err)
	boot.RepositorySettings, err = repositorySettings(env)
	problems.invalid("DISPATCH_REPOSITORY_SETTINGS", err)
	boot.ForwardMergeManualResults, err = settingOn(env, "DISPATCH_FORWARD_MERGE_MANUAL_RESULTS")
	problems.invalid("DISPATCH_FORWARD_MERGE_MANUAL_RESULTS", err)
	return boot
}
