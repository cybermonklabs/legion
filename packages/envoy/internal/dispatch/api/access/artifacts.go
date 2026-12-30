package access

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func resolveDocumentReference[T any](
	ctx context.Context,
	s *core.Server,
	q core.Queryer,
	target core.ArtifactTarget,
	reference string,
	bySlug func(slug string) (T, error),
	byID func(id string) (T, error),
) (T, error) {
	return core.ResolveDocumentReferenceMatch(ctx, s, q, target, reference, bySlug, func(matched model.Artifact) (T, error) {
		return byID(matched.ID)
	})
}
