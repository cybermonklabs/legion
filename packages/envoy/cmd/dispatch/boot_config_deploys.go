package main

import "github.com/sjawhar/envoy/internal/dispatch/api"

type deploysBootConfig struct {
	DeployRecorderRows api.DeployRecorderRows
}

func collectBootDeploysFeatures(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	var err error
	boot.DeployRecorderRows, err = api.ParseDeployRecorderRows(env.get("DISPATCH_DEPLOY_RECORDER_ROWS"))
	problems.invalid("DISPATCH_DEPLOY_RECORDER_ROWS", err)
	return boot
}

func fillDeploysDepsInput(boot bootConfig, input *api.DeploysDepsInput) {
	input.DeployRecorderRows = boot.DeployRecorderRows
}
