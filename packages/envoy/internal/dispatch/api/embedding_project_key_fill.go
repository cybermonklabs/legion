package api

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const embeddingProjectKeyFillLease = "embeddings-project-key-fill"

const embeddingProjectKeyFillRetry = 5 * time.Minute

func RunEmbeddingProjectKeyFill(ctx context.Context, database *store.Store, leases duty.Leases) {
	runEmbeddingProjectKeyFillOn(ctx, clock.Real(), database, leases)
}

func runEmbeddingProjectKeyFillOn(ctx context.Context, c clock.Clock, database *store.Store, leases duty.Leases) {
	runLeasedFill(ctx, c, leases, embeddingProjectKeyFillLease, fillLoop{
		fill:           database.FillEmbeddingProjectKeys,
		done:           func(ctx context.Context) (bool, error) { return store.EmbeddingProjectKeyFillDone(ctx, database.Pool) },
		retry:          embeddingProjectKeyFillRetry,
		gone:           store.ErrEmbeddingProjectKeyProgressGone,
		table:          "embeddings_project_key_backfill",
		failedLine:     "dispatch: the embeddings project_key fill failed",
		doneFailedLine: "dispatch: reading whether the embeddings project_key fill is finished failed",
		goneLine:       "dispatch: the embeddings project_key fill has no progress row to record its place in, so this process will not try to fill again",
	})
}
