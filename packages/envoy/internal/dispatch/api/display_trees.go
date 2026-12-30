package api

import (
	"context"

	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func varyOnDisplayTrees(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", core.DisplayTreesHeader)
		handler(w, r)
	}
}

func shapedAsks(asks []model.Ask, reader *core.DisplayTreeReader) []core.ShapedAsk {
	if asks == nil {
		return nil
	}
	reads := make([]core.ShapedAsk, len(asks))
	for index := range asks {
		reads[index].Ask = asks[index]
		reads[index].Shape(reader)
	}
	return reads
}

func artifactReviewReads(reviews []model.ArtifactReview, reader *core.DisplayTreeReader) []core.ArtifactReviewRead {
	if reviews == nil {
		return nil
	}
	reads := make([]core.ArtifactReviewRead, len(reviews))
	for index := range reviews {
		reads[index] = core.ArtifactReviewRead{ArtifactReview: reviews[index]}
		reads[index].Shape(reader)
	}
	return reads
}

func newArtifactApprovalRead(ctx context.Context, approval model.ArtifactApproval, trees bool) displaymodel.ArtifactApprovalWithTree {
	read := displaymodel.ArtifactApprovalWithTree{ArtifactApproval: approval}
	core.ShapeBuilt(ctx, trees, func(reader *core.DisplayTreeReader) {
		reader.TextOf(&read.ReasonTree, approval.Reason)
	})
	return read
}
