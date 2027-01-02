//go:build testhooks

package documentkit

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// What the tests of documents alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func ArtifactUploadInputSuppliedForTest(v *ArtifactUploadInput) *model.Actor { return v.Supplied }

var ArtifactUploadMediaTypeForTest = ArtifactUploadMediaType

var BlockDigestsAtTheCutStatementForTest = blockDigestsAtTheCutStatement

var BlockReferencesStatementForTest = blockReferencesStatement

var CheckTextsAtTheCutStatementForTest = CheckTextsAtTheCutStatement

var DocumentsNearestForTest = documentsNearest

var IsArtifactNotFoundForTest = IsArtifactNotFound

var ServerNextArtifactSlugForTest = func(s *core.Server, ctx context.Context, q core.Queryer, target core.ArtifactTarget, name string) (string, error) {
	return Of(s).NextArtifactSlug(ctx, q, target, name)
}
