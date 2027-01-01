//go:build testhooks

package apitest

import (
	"context"
	"fmt"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const AnchorEventSpec = "Intro.\n\nAlpha beta.\n\nOutro.\n"

type AnchorFields struct {
	Quote    string  `json:"quote"`
	Orphaned bool    `json:"orphaned"`
	BlockID  *string `json:"block_id"`
}

func (a AnchorFields) String() string {
	block := "null"
	if a.BlockID != nil {
		block = strconv.Quote(*a.BlockID)
	}
	return fmt.Sprintf("quote %q orphaned %t block_id %s", a.Quote, a.Orphaned, block)
}

type KindEvent struct {
	ID      int64
	Payload []byte
}

func KindEventsAfter(t *testing.T, database *store.Store, kind, id string, after int64) []KindEvent {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select id, payload from events
		where type = $1 and payload->>'id' = $2 and id > $3 order by id
	`, kind, id, after)
	if err != nil {
		t.Fatalf("read the %s events of %s after the event %d: %v", kind, id, after, err)
	}
	stored, err := pgx.CollectRows(rows, pgx.RowToStructByPos[KindEvent])
	if err != nil {
		t.Fatalf("read the %s events of %s after the event %d: %v", kind, id, after, err)
	}
	if len(stored) == 0 {
		t.Fatalf("the write stored no %s of %s after the event %d", kind, id, after)
	}
	return stored
}
