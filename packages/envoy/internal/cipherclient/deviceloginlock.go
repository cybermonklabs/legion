package cipherclient

import (
	"context"
	"time"
)

func withDeviceLoginLock(ctx context.Context, path string, stale time.Duration, work func(held func() (bool, error)) error) error {
	return errDeviceLoginSkeleton
}
