package main

import (
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/dashboard"
	"github.com/sjawhar/envoy/internal/dispatch/readiness"
)

// readinessBuild identifies the prerequisites of a server with this executable and boot config.
func readinessBuild(boot bootConfig) (readiness.Build, error) {
	dist, err := defaultWebDistDir(boot.WebDist)
	if err != nil {
		return readiness.Build{}, fmt.Errorf("resolve dashboard directory: %w", err)
	}
	build, _, err := readinessBuildForDist(boot, dist)
	return build, err
}

// readinessBuildForDist also returns the entry chunk the serving process gives its router.
// The decisions receipt needs a release ID only when the decisions step is not held.
func readinessBuildForDist(boot bootConfig, dist string) (readiness.Build, string, error) {
	build := readiness.Build{ParentStatusRule: boot.ParentStatusRule, HoldDecisionsStep: boot.HoldDecisionsStep}
	var err error
	if !boot.HoldDecisionsStep {
		build.ReleaseBuild, err = releaseBuild()
		if err != nil {
			return readiness.Build{}, "", err
		}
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
