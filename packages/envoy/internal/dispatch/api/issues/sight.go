package issues

import (
	"context"

	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

func seenReferences(ctx context.Context, read refs.References) refs.References {
	viewer, held := core.ViewerFrom(ctx)
	if !held || access.SeesEveryRow(viewer) {
		return read
	}
	noProject := func(link model.ReferenceLink) bool { return link.Node.Project == "" }
	read.Links = slices.DeleteFunc(slices.Clone(read.Links), noProject)
	read.LinkedFrom = slices.DeleteFunc(slices.Clone(read.LinkedFrom), noProject)
	return read
}
