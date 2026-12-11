package store

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestTheStoresLaneCopiesAreRecordsLanes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		kind record.OutboxKind
		lane string
	}{
		{record.OutboxKindClaimRelease, claimReleaseLane},
		{record.OutboxKindRoleHoldersPublish, roleHoldersPublishLane},
	} {
		if want := string(record.LaneOf(tc.kind)); tc.lane != want {
			t.Errorf("lane of %s = %q, record names %q", tc.kind, tc.lane, want)
		}
	}
}

func TestAnIdleReleaseRowWithoutALaneIsRefused(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := insertOutboxRow(ctx, tx, "legion", "LEGION-1", IdleReleaseRow{Kind: "issue_release", Payload: []byte(`{}`)})
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "it names no lane") {
		t.Fatalf("queue without a lane = %v, want the lane refusal", err)
	}
	var count int
	if err := st.Pool().QueryRow(ctx, `select count(*) from outbox`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("outbox after refusal = %d rows, %v; want none", count, err)
	}
}
