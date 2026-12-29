package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func varyOnDisplayTrees(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", texttrees.Header)
		handler(w, r)
	}
}

func artifactReviewReads(reviews []model.ArtifactReview, reader *texttrees.Reader) []core.ArtifactReviewRead {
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

func newArtifactApprovalRead(approval model.ArtifactApproval, trees bool) displaymodel.ArtifactApprovalWithTree {
	read := displaymodel.ArtifactApprovalWithTree{ArtifactApproval: approval}
	texttrees.ShapeBuilt(trees, func(reader *texttrees.Reader) {
		reader.TextOf(&read.ReasonTree, approval.Reason)
	})
	return read
}

func newAskResolutionWithTree(resolution *model.AskResolution, reader *texttrees.Reader) *displaymodel.AskResolutionWithTree {
	read := texttrees.AskResolutionWithTree(resolution)
	if read != nil {
		reader.Text(&read.ReasonTree, resolution.Reason)
	}
	return read
}
