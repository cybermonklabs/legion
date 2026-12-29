package api

import (
	"cmp"
	"context"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

const anchorArtifactSpellingFillLease = "anchor-artifact-spelling-fill"

const anchorArtifactSpellingFillRetry = 5 * time.Minute

func RunAnchorArtifactSpellingFill(ctx context.Context, documents *docs.Service, leases duty.Leases, retry time.Duration) {
	runLeasedFill(ctx, clock.Real(), leases, anchorArtifactSpellingFillLease, fillLoop{
		fill:           documents.FillAnchorArtifactSpellings,
		done:           documents.AnchorArtifactSpellingFillDone,
		retry:          cmp.Or(retry, anchorArtifactSpellingFillRetry),
		gone:           docs.ErrAnchorArtifactSpellingFillGone,
		table:          "anchor_artifact_spelling_fill",
		failedLine:     "dispatch: the anchor artifact spelling fill failed",
		doneFailedLine: "dispatch: reading whether the anchor artifact spelling fill is finished failed",
		goneLine:       "dispatch: the anchor artifact spelling fill has no record to keep its counts in, so this process will not try to rewrite again",
	})
}
