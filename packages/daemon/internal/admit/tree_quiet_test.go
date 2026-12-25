package admit

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/record"
)

const (
	quietRoot  = "LEGION-208"
	quietChild = "LEGION-209"
	quietDone  = "LEGION-210"
)

func markMoved(t *testing.T, pool *pgxpool.Pool, key string, at time.Time) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().MarkIssueMoved(context.Background(), tx, key, at); err != nil {
			t.Fatalf("mark %s moved at %s: %v", key, at.Format(time.RFC3339Nano), err)
		}
	})
	if got := movedAt(t, pool, key); !got.Equal(at) {
		t.Fatalf("the record of %s says it last moved at %s, want %s, the moment of the fact",
			key, got.Format(time.RFC3339Nano), at.Format(time.RFC3339Nano))
	}
}
