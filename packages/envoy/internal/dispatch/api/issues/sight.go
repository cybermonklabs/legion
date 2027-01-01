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

func projectSeen(ctx context.Context) func(project string) bool {
	viewer, held := core.ViewerFrom(ctx)
	every := !held || access.SeesEveryRow(viewer)
	return func(project string) bool { return every || project != "" }
}

func seenReferences(ctx context.Context, q store.Queryer, read refs.References) (refs.References, error) {
	seen := projectSeen(ctx)
	direct, err := directPostLinks(ctx, q, seen, read.Links, read.LinkedFrom)
	if err != nil {
		return refs.References{}, err
	}
	unseen := func(link model.ReferenceLink) bool { return !seen(link.Node.Project) && !direct[link.Node.ID] }
	read.Links = slices.DeleteFunc(slices.Clone(read.Links), unseen)
	read.LinkedFrom = slices.DeleteFunc(slices.Clone(read.LinkedFrom), unseen)
	return read, nil
}

func directPostLinks(ctx context.Context, q store.Queryer, seen func(project string) bool, lists ...[]model.ReferenceLink) (map[string]bool, error) {
	var ids []string
	for _, links := range lists {
		for _, link := range links {
			if link.Node.Kind == string(refs.ItemComment) && !seen(link.Node.Project) {
				ids = append(ids, link.Node.ID)
			}
		}
	}
	return core.DirectPostIDs(ctx, q, ids)
}
