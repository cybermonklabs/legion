package issues

import (
	"context"

	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func seenReferences(ctx context.Context, q store.Queryer, read refs.References) (refs.References, error) {
	viewer, held := core.ViewerFrom(ctx)
	if !held || access.SeesEveryRow(viewer) {
		return read, nil
	}
	direct, err := directPostLinks(ctx, q, read.Links, read.LinkedFrom)
	if err != nil {
		return refs.References{}, err
	}
	noProject := func(link model.ReferenceLink) bool { return link.Node.Project == "" && !direct[link.Node.ID] }
	read.Links = slices.DeleteFunc(slices.Clone(read.Links), noProject)
	read.LinkedFrom = slices.DeleteFunc(slices.Clone(read.LinkedFrom), noProject)
	return read, nil
}

func directPostLinks(ctx context.Context, q store.Queryer, lists ...[]model.ReferenceLink) (map[string]bool, error) {
	var ids []string
	for _, links := range lists {
		for _, link := range links {
			if link.Node.Kind == string(refs.ItemComment) && link.Node.Project == "" {
				ids = append(ids, link.Node.ID)
			}
		}
	}
	return core.DirectPostIDs(ctx, q, ids)
}
