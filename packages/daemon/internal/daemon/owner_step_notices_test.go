package daemon

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// queuedNoticesOf is every notice of issue the outbox holds, decoded, in the order written.
func queuedNoticesOf(t *testing.T, pool *store.Pool, issue string) []record.Notice {
	t.Helper()
	rows, err := pool.Query(context.Background(), "select payload from outbox where kind = $1 and issue = $2 order by id",
		string(record.OutboxKindNotice), issue)
	if err != nil {
		t.Fatalf("read %s's queued notices: %v", issue, err)
	}
	defer rows.Close()
	var notices []record.Notice
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			t.Fatalf("read a queued notice: %v", err)
		}
		var notice record.Notice
		if err := json.Unmarshal(payload, &notice); err != nil {
			t.Fatalf("decode the queued notice %s: %v", payload, err)
		}
		notices = append(notices, notice)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read %s's queued notices: %v", issue, err)
	}
	return notices
}
