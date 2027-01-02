package search

import (
	"context"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
)

func fixedRelatedViewer(viewer model.Viewer) func(context.Context) (model.Viewer, error) {
	return func(context.Context) (model.Viewer, error) { return viewer, nil }
}
