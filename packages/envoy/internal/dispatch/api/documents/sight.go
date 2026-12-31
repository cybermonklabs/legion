package documents

import (
	"context"

	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func seenOutgoing(ctx context.Context, outgoing []model.OutgoingReference) []model.OutgoingReference {
	seen := core.ReferenceSeen(ctx)
	return slices.DeleteFunc(outgoing, func(edge model.OutgoingReference) bool {
		return edge.Artifact != nil && !seen(edge.Artifact.Project)
	})
}

func seenReferencedBy(ctx context.Context, q store.Queryer, referencedBy []model.ReferencedBy) ([]model.ReferencedBy, error) {
	viewer, held := core.ViewerFrom(ctx)
	if !held || access.SeesEveryRow(viewer) {
		return referencedBy, nil
	}
	var ids []string
	for _, edge := range referencedBy {
		if edge.Kind == string(refs.ItemComment) && edge.Project == "" {
			ids = append(ids, edge.ID)
		}
	}
	direct, err := core.DirectPostIDs(ctx, q, ids)
	if err != nil {
		return nil, err
	}
	seen := core.ReferenceSeen(ctx)
	return slices.DeleteFunc(referencedBy, func(edge model.ReferencedBy) bool { return !seen(edge.Project) && !direct[edge.ID] }), nil
}
