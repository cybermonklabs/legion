//go:build !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd && !solaris

package cipherclient

import (
	"context"
	"os"
)

func lockSessionCache(ctx context.Context, _ sessionCacheLookup, _ bool) (*lockedSessionCache, error) {
	return nil, ctx.Err()
}

func openSessionCacheFile(_ *os.Root, _ string, _ int) *os.File {
	return nil
}
