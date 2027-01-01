package sightkit

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func ReadCallerRow(ctx context.Context, q store.Queryer, of routing.ProjectPath, path wirekit.PathValues, viewer model.Viewer) (found, sees bool, err error) {
	if access.SeesEveryRow(viewer) {
		viewer = *model.ServerViewer
	}
	return ReadSightRow(ctx, q, of, path, viewer)
}
