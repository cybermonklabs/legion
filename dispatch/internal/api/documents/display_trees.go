package documents

import (
	"context"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/documentkit"
	"github.com/cybermonklabs/legion/dispatch/internal/displaymodel"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/texttrees"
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
