package admit

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func steppedAt(t *testing.T, pool *pgxpool.Pool, token claim.Token, at time.Time) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `update claims set step_at = $2, turn_started_at = $3 where token = $1`,
		string(token), at, at.Add(-10*time.Minute)); err != nil {
		t.Fatalf("record the last step of the claim %s: %v", token, err)
	}
}

func tickNotice(t *testing.T, pool *pgxpool.Pool) record.Notice {
	t.Helper()
	var queued []record.ControllerNotice
	for _, row := range effects(t, pool) {
		if row.kind != record.OutboxKindControllerNotice {
			continue
		}
		notice, ok := row.payload.(record.ControllerNotice)
		if !ok {
			t.Fatalf("a controller notice row carries %#v, want a controller notice", row.payload)
		}
		queued = append(queued, notice)
	}
	if len(queued) != 1 || queued[0].Kind != record.TickNotice {
		t.Fatalf("the controller notices = %#v, want the one tick this pass queued", queued)
	}
	return record.Notice(queued[0])
}
