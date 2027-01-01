package sightkit

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ReadCallerRow says whether the thing that path names exists, and whether viewer sees it. The filter of a list
// for one thing calls it, as the example at core.SnapshotViewerOf shows.
func ReadCallerRow(ctx context.Context, q store.Queryer, of routing.ProjectPath, path wirekit.PathValues, viewer model.Viewer) (found, sees bool, err error) {
	if access.SeesEveryRow(viewer) {
		viewer = *model.ServerViewer
	}
	return ReadSightRow(ctx, q, of, path, viewer)
}
