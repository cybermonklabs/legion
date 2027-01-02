package documents

import (
	"context"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func artifactReviewReads(reviews []documentkit.ArtifactReviewRead, reader *texttrees.Reader) []documentkit.ArtifactReviewRead {
	for index := range reviews {
		reviews[index].Shape(reader)
	}
	return reviews
}

func newArtifactApprovalRead(approval model.ArtifactApproval, trees bool) displaymodel.ArtifactApprovalWithTree {
	read := displaymodel.ArtifactApprovalWithTree{ArtifactApproval: approval}
	texttrees.ShapeBuilt(trees, func(reader *texttrees.Reader) {
		reader.TextOf(&read.ReasonTree, approval.Reason)
	})
	return read
}

func ArtifactReads(ctx context.Context, artifacts []model.Artifact, reader *texttrees.Reader) []documentkit.ArtifactRead {
	return documentkit.ArtifactReadsWithVersionCounts(ctx, artifacts, nil, reader)
}
