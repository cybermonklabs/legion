package issues

import (
	"context"

	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

func projectSeen(ctx context.Context) func(project string) bool {
	viewer, held := core.ViewerFrom(ctx)
	every := !held || access.SeesEveryRow(viewer)
	return func(project string) bool { return every || project != "" }
}

func seenReferences(ctx context.Context, read refs.References) refs.References {
	seen := projectSeen(ctx)
	unseen := func(link model.ReferenceLink) bool { return !seen(link.Node.Project) }
	read.Links = slices.DeleteFunc(slices.Clone(read.Links), unseen)
	read.LinkedFrom = slices.DeleteFunc(slices.Clone(read.LinkedFrom), unseen)
	return read
}
