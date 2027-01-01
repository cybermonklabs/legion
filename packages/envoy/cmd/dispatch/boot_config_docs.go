package main

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/readiness"
)

type docsBootConfig struct {
	// kept for one release: decisions-step
	readiness.DecisionsStepHold
	MaxDocConnections  int
	OpenDocumentsLimit int64
	// kept for one release: decisions-step
	DecisionsStepInterval time.Duration
}

func collectBootDocsCore(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	maxDocConnections, _, err := integerSetting(env, "DISPATCH_MAX_DOC_CONNECTIONS")
	boot.MaxDocConnections = int(maxDocConnections)
	problems.invalid("DISPATCH_MAX_DOC_CONNECTIONS", err)
	boot.OpenDocumentsLimit, _, err = integerSetting(env, "DISPATCH_OPEN_DOCUMENTS_LIMIT")
	problems.invalid("DISPATCH_OPEN_DOCUMENTS_LIMIT", err)
	return boot
}
