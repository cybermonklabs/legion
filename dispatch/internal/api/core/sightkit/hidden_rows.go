package sightkit

import (
	"context"

	"github.com/cybermonklabs/legion/dispatch/internal/access"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/wirekit"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

func ReadCallerRow(ctx context.Context, q store.Queryer, of routing.ProjectPath, path wirekit.PathValues, viewer model.Viewer) (found, sees bool, err error) {
	if access.SeesEveryRow(viewer) {
		viewer = *model.ServerViewer
	}
	return ReadSightRow(ctx, q, of, path, viewer)
}
