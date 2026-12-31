package main

import (
	"time"

	"github.com/sjawhar/envoy/internal/clock"
)

type checksBootConfig struct {
	VerdictAppID            string
	CIReconcileAtStart      bool
	CIReconcileInterval     time.Duration
	CIReconcilePassDeadline clock.Deadline
}

func collectBootChecksFeatures(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	var err error
	boot.VerdictAppID, err = verdictAppID(env)
	problems.invalid("DISPATCH_VERDICT_APP_ID", err)
	return boot
}
