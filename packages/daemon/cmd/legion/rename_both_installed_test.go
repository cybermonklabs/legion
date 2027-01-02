package main

import (
	"context"

	"github.com/cybermonklabs/legion/packages/daemon/internal/appauth"
)

type installedOnBoth struct{ namedTokens }

func (installedOnBoth) InstalledOwners(context.Context, appauth.AppRole) ([]string, error) {
	return []string{"cybermonklabs", "sjawhar"}, nil
}
