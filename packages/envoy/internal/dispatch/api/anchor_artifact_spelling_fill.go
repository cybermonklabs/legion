package api

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

// anchorArtifactSpellingFillLease names the lease the one rewrite of the legacy document
// spellings in anchors runs under (docs.Service.FillAnchorArtifactSpellings). Two server
// processes in a roll must never both rewrite: each row is written in a transaction of its own
// under that row's owner lock, so the second would wait on every lock the first holds and find
// each row already rewritten, paying a lock wait and a read a row for nothing.
//
// Lower case and hyphenated, saying what the pass does rather than which release wanted it, as
// every other lease name is (they are listed in store.LeasePoolSize's comment).
const anchorArtifactSpellingFillLease = "anchor-artifact-spelling-fill"

// anchorArtifactSpellingFillRetry is how long a process waits before trying for the lease again
// after a try that neither finished the rewrite nor ran at all, for the reason
// embeddingProjectKeyFillRetry gives: a holder that dies mid-pass costs the rewrite that wait
// rather than lasting until something next boots. Five minutes, as the embeddings and search
// items fills wait.
const anchorArtifactSpellingFillRetry = 5 * time.Minute

// RunAnchorArtifactSpellingFill makes docs.Service.FillAnchorArtifactSpellings' pass under
// anchorArtifactSpellingFillLease, and keeps trying for that lease until the rewrite's record
// reads done, whichever process finishes it. The boot starts it in the background
// (cmd/dispatch/startup_store_loops.go), which is where what it does and why it does not block
// the boot is written; this is the lease around it.
//
// Its loop is runLeasedFill's (api/leased_fill.go), for the reasons given there: duty.Exclusive
// makes one attempt, so the process that skipped tries again every
// anchorArtifactSpellingFillRetry, jittered; duty's loops tick for ever and gate on a period, and
// a pass made once in the life of a release has no period. What it logs is the rewrite's own
// lines and duty's "leased pass skipped" for each try that found the lease held. A failure is
// logged and the process serves on, and a shutdown is no failure. The one failure it stops on
// for good is the rewrite's record not being there to read (docs.ErrAnchorArtifactSpellingFillGone):
// waiting brings neither the row nor its table back.
func RunAnchorArtifactSpellingFill(ctx context.Context, documents *docs.Service, leases duty.Leases) {
	runLeasedFill(ctx, clock.Real(), leases, anchorArtifactSpellingFillLease, fillLoop{
		fill:           documents.FillAnchorArtifactSpellings,
		done:           documents.AnchorArtifactSpellingFillDone,
		retry:          anchorArtifactSpellingFillRetry,
		gone:           docs.ErrAnchorArtifactSpellingFillGone,
		table:          "anchor_artifact_spelling_fill",
		failedLine:     "dispatch: the anchor artifact spelling fill failed",
		doneFailedLine: "dispatch: reading whether the anchor artifact spelling fill is finished failed",
		goneLine:       "dispatch: the anchor artifact spelling fill has no record to keep its counts in, so this process will not try to rewrite again",
	})
}
