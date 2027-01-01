package main

import (
	"errors"
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/dashboard"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/readiness"
)

func readinessBuild(boot bootConfig) (readiness.Build, error) {
	dist, err := defaultWebDistDir(boot.WebDist)
	if err != nil {
		return readiness.Build{}, fmt.Errorf("resolve dashboard directory: %w", err)
	}
	build, _, err := readinessBuildForDist(boot, dist)
	return build, err
}

func readinessBuildForDist(boot bootConfig, dist string) (readiness.Build, string, error) {
	build := readiness.Build{ParentStatusRepair: len(boot.ParentStatusRuleProjects) > 0, DecisionsStepHold: boot.DecisionsStepHold}
	var err error
	build.ReleaseBuild, err = releaseBuild()
	if err != nil {
		return readiness.Build{}, "", err
	}
	var entry string
	build.DashboardBuild, entry, err = dashboard.BuildID(dist)
	if errors.Is(err, dashboard.ErrNoBuild) {
		return build, "", nil
	}
	if err != nil {
		return readiness.Build{}, "", fmt.Errorf("read dashboard build: %w", err)
	}
	build.DashboardAssets, err = dashboard.ListAssets(dist)
	if err != nil {
		return readiness.Build{}, "", fmt.Errorf("list dashboard assets: %w", err)
	}
	return build, entry, nil
}
