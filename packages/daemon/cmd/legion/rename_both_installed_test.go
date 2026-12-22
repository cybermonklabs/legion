package main

import (
	"context"

	"github.com/sjawhar/legion/daemon/internal/appauth"
)

// installedOnBoth is namedTokens with the App installed on both accounts of the configured pair:
// cybermonklabs, which holds the repository sjawhar/legion moved to, and sjawhar, which holds
// every other repository of that account. That is this deployment's own case: the implement App's
// sjawhar installation holds 151 repositories and not cybermonklabs/legion.
type installedOnBoth struct{ namedTokens }

func (installedOnBoth) InstalledOwners(context.Context, appauth.AppRole) ([]string, error) {
	return []string{"cybermonklabs", "sjawhar"}, nil
}
