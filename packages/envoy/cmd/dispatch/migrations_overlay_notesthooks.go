//go:build !testhooks

package main

import "fmt"

const migrationsOverlayTestHooks = false

func useMigrationsOverlay(string) error {
	return fmt.Errorf("%s requires a build with the testhooks tag", migrationsOverlaySetting)
}
