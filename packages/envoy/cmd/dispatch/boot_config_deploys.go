package main

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type deploysBootConfig struct {
	DeployRecorderRows core.DeployRecorderRows
}

func collectBootDeploysFeatures(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	var err error
	boot.DeployRecorderRows, err = api.ParseDeployRecorderRows(env.get("DISPATCH_DEPLOY_RECORDER_ROWS"))
	problems.invalid("DISPATCH_DEPLOY_RECORDER_ROWS", err)
	return boot
}
