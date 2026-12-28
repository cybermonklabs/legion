package main

import (
	"context"
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/textversions"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/textversions/textversionstest"
	dispatchversions "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/versions"
)

var restoreTemplate = storetest.Filled{Key: "the restore test's short specs of each version kind", Fill: fillRestoreTemplate}

var restoreKinds textversionstest.VersionKinds

func fillRestoreTemplate(ctx context.Context, database *store.Store) error {
	var kinds textversionstest.VersionKinds
	if err := textversionstest.WriteFixture(ctx, func(t textversionstest.Failer) {
		textversionstest.SeedProject(t, database)
		kinds = textversionstest.WriteVersionKinds(t, database, events.NewBroker())
	}); err != nil {
		return fmt.Errorf("write the versions of each kind: %w", err)
	}
	if err := textversions.FillToHorizon(ctx, database, events.NewHorizon(database.Pool), dispatchversions.HeadForm); err != nil {
		return fmt.Errorf("fill the versions' events: %w", err)
	}
	restoreKinds = kinds
	return nil
}
