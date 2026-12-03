package main

import (
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/dashboard"
	"github.com/sjawhar/envoy/internal/dispatch/readiness"
)

// readinessBuild identifies the prerequisites of a server with this executable and boot config.
func readinessBuild(boot bootConfig) (readiness.Build, error) {
	build := readiness.Build{ParentStatusRule: boot.ParentStatusRule, HoldDecisionsStep: boot.HoldDecisionsStep}
	var err error
	build.ReleaseBuild, err = releaseBuild()
	if err != nil {
		return readiness.Build{}, err
	}
	dist, err := defaultWebDistDir(boot.WebDist)
	if err != nil {
		return readiness.Build{}, fmt.Errorf("resolve dashboard directory: %w", err)
	}
	build.DashboardBuild, _, err = dashboard.BuildID(dist)
	if errors.Is(err, dashboard.ErrNoBuild) {
		return build, nil
	}
	if err != nil {
		return readiness.Build{}, fmt.Errorf("read dashboard build: %w", err)
	}
	build.DashboardAssets, err = dashboard.ListAssets(dist)
	if err != nil {
		return readiness.Build{}, fmt.Errorf("list dashboard assets: %w", err)
	}
	return build, nil
}
