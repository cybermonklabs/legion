//go:build testhooks

package documentkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// What the tests of documents alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func ArtifactUploadInputSuppliedForTest(v *ArtifactUploadInput) *model.Actor { return v.Supplied }

var ArtifactUploadMediaTypeForTest = ArtifactUploadMediaType

var BlockDigestsAtTheCutStatementForTest = BlockDigestsAtTheCutStatement

var CheckTextsAtTheCutStatementForTest = CheckTextsAtTheCutStatement

var DocumentsNearestForTest = documentsNearest

var IsArtifactNotFoundForTest = IsArtifactNotFound
