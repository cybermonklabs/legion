package main

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
)

type deploysBootConfig struct {
	DeployRecorderRows   core.DeployRecorderRows
	DeployRecorderOrigin int64
}

func collectBootDeploysFeatures(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	var err error
	boot.DeployRecorderRows, err = delivery.ParseDeployRecorderRows(env.get("DISPATCH_DEPLOY_RECORDER_ROWS"))
	problems.invalid("DISPATCH_DEPLOY_RECORDER_ROWS", err)
	boot.DeployRecorderOrigin, err = deployRecorderOrigin(env.get("DISPATCH_DEPLOY_RECORDER_ORIGIN"))
	problems.invalid("DISPATCH_DEPLOY_RECORDER_ORIGIN", err)
	return boot
}

// deployRecorderOrigin reads DISPATCH_DEPLOY_RECORDER_ORIGIN: the GitHub id of the one repository
// whose runs produce the Apply receipts this deployment takes. Unset, it is zero and every receipt
// is refused.
func deployRecorderOrigin(value string) (int64, error) {
	const setting = "DISPATCH_DEPLOY_RECORDER_ORIGIN"
	if strings.TrimSpace(value) == "" {
		return 0, nil
	}
	id, err := strconv.ParseInt(value, 10, 64)
	if err != nil || id < 1 || value != strconv.FormatInt(id, 10) {
		return 0, fmt.Errorf("%s (%q) is no GitHub repository id: write it as a positive decimal number", setting, value)
	}
	return id, nil
}
