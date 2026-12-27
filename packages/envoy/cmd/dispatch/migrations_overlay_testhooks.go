//go:build testhooks

package main

import (
	"fmt"
	"log/slog"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const migrationsOverlayTestHooks = true

func useMigrationsOverlay(dir string) error {
	digest, err := store.UseMigrationsOverlay(dir)
	if err != nil {
		return fmt.Errorf("%s: %w", migrationsOverlaySetting, err)
	}
	added, replaced, hidden := store.MigrationsOverlayCounts()
	slog.Info(migrationsOverlayAppliedLine, "digest", digest, "added", added, "replaced", replaced, "hidden", hidden)
	return nil
}
