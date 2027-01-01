package documents

import (
	"context"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

func artifactReviewReads(reviews []model.ArtifactReview, reader *texttrees.Reader) []documentkit.ArtifactReviewRead {
	if reviews == nil {
		return nil
	}
	reads := make([]documentkit.ArtifactReviewRead, len(reviews))
	for index := range reviews {
		reads[index] = documentkit.ArtifactReviewRead{ArtifactReview: reviews[index]}
		reads[index].Shape(reader)
	}
	return reads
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
