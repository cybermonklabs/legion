package main

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/filltest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
	dispatchversions "github.com/sjawhar/envoy/internal/dispatch/versions"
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
	if err := filltest.ToHorizon(ctx, database, events.NewHorizon(database.Pool), dispatchversions.HeadForm); err != nil {
		return fmt.Errorf("fill the versions' events: %w", err)
	}
	restoreKinds = kinds
	return nil
}
