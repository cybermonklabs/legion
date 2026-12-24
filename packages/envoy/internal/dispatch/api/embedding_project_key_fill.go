package api

import (
	"cmp"
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const embeddingProjectKeyFillLease = "embeddings-project-key-fill"

const embeddingProjectKeyFillRetry = 5 * time.Minute

func RunEmbeddingProjectKeyFill(ctx context.Context, database *store.Store, leases duty.Leases, retry time.Duration) {
	runEmbeddingProjectKeyFillOn(ctx, clock.Real(), database, leases, retry)
}

func runEmbeddingProjectKeyFillOn(ctx context.Context, c clock.Clock, database *store.Store, leases duty.Leases, retry time.Duration) {
	retry = cmp.Or(retry, embeddingProjectKeyFillRetry)
	runLeasedFill(ctx, c, leases, embeddingProjectKeyFillLease, fillLoop{
		fill:           database.FillEmbeddingProjectKeys,
		done:           database.EmbeddingProjectKeyFillDone,
		retry:          retry,
		gone:           store.ErrEmbeddingProjectKeyProgressGone,
		table:          "embeddings_project_key_backfill",
		failedLine:     "dispatch: the embeddings project_key fill failed",
		doneFailedLine: "dispatch: reading whether the embeddings project_key fill is finished failed",
		goneLine:       "dispatch: the embeddings project_key fill has no progress row to record its place in, so this process will not try to fill again",
	})
}
