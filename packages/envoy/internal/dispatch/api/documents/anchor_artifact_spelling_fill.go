package documents

import (
	"cmp"
	"context"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
)

const anchorArtifactSpellingFillLease = "anchor-artifact-spelling-fill"

const anchorArtifactSpellingFillRetry = 5 * time.Minute

func RunAnchorArtifactSpellingFill(ctx context.Context, documents *docs.Service, leases duty.Leases, retry time.Duration) {
	search.RunLeasedFill(ctx, clock.Real(), leases, anchorArtifactSpellingFillLease, cmp.Or(retry, anchorArtifactSpellingFillRetry), search.FillLoop{
		Fill:           documents.FillAnchorArtifactSpellings,
		Done:           documents.AnchorArtifactSpellingFillDone,
		Gone:           docs.ErrAnchorArtifactSpellingFillGone,
		Table:          "anchor_artifact_spelling_fill",
		FailedLine:     "dispatch: the anchor artifact spelling fill failed",
		DoneFailedLine: "dispatch: reading whether the anchor artifact spelling fill is finished failed",
		GoneLine:       "dispatch: the anchor artifact spelling fill has no record to keep its counts in, so this process will not try to rewrite again",
	})
}
