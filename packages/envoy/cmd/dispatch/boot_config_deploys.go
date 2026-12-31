package main

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/delivery"
)

type deploysBootConfig struct {
	DeployRecorderRows core.DeployRecorderRows
}

func collectBootDeploysFeatures(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	var err error
	boot.DeployRecorderRows, err = delivery.ParseDeployRecorderRows(env.get("DISPATCH_DEPLOY_RECORDER_ROWS"))
	problems.invalid("DISPATCH_DEPLOY_RECORDER_ROWS", err)
	return boot
}
