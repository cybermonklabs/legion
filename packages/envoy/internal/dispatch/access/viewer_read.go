package access

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func ViewerReads(viewer model.Viewer, project string) bool {
	return viewer.All || slices.Contains(viewer.Sees, project)
}
