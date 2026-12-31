package admit

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func statusWritesOf(t *testing.T, pool *pgxpool.Pool, key string) []record.StatusWrite {
	t.Helper()
	rows, err := pool.Query(context.Background(),
		"select payload from outbox where issue = $1 and kind = $2 order by id", key, string(record.OutboxKindDispatchStatus))
	if err != nil {
		t.Fatalf("read the status writes of %s: %v", key, err)
	}
	defer rows.Close()
	var writes []record.StatusWrite
	for rows.Next() {
		var write record.StatusWrite
		if err := rows.Scan(&write); err != nil {
			t.Fatalf("decode a status write of %s: %v", key, err)
		}
		writes = append(writes, write)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the status writes of %s: %v", key, err)
	}
	return writes
}

func TestAReleasedChildsFirstPhaseTellsDispatchItIsInProgress(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := cfTree(t, pool, 3)
	openGate(t, pool, admission, "gate-approved")

	seedMirrorChild(t, pool, cfFirst, "todo", cfRoot)
	releaseChild(t, pool, admission, "release-first", cfFirst, cfRoot, 9)
	tickWithChildAdmissions(t, pool, admission, "current-child", childAdmissionFixture{cfFirst, cfRoot, 9})

	child := issue(t, pool, cfFirst)
	if child.Status != "in_progress" || !holdsSlot(t, pool, cfFirst) || architectStarts(t, pool, cfFirst) != 1 {
		t.Fatalf("the released child = %#v, want it in progress with its own slot and architect", child)
	}
	writes := statusWritesOf(t, pool, cfFirst)
	if len(writes) != 1 || writes[0].Status != "in_progress" || writes[0].Kind != record.OrdinaryStatusRow {
		t.Fatalf("the status writes queued for the released child = %#v, want one ordinary write of in_progress", writes)
	}
}

func TestAChildPromotedByALaterPassTellsDispatchItIsInProgress(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := cfTree(t, pool, 1)
	openGate(t, pool, admission, "gate-approved")
	seedStarted(t, pool, "LEGION-90", phase.Implementing, nil)
	seedMirrorChild(t, pool, cfFirst, "todo", cfRoot)
	releaseChild(t, pool, admission, "release-first", cfFirst, cfRoot, 9)

	if waiting := issue(t, pool, cfFirst); waiting.Phase != phase.Admitted || len(statusWritesOf(t, pool, cfFirst)) != 0 {
		t.Fatalf("the released child at a full cap = %#v with %#v queued, want it admitted with no status write: it waits in the line",
			waiting, statusWritesOf(t, pool, cfFirst))
	}

	tickWithChildAdmissions(t, pool, quiet(t, 3), "tick-with-room", childAdmissionFixture{cfFirst, cfRoot, 9})
	promoted := issue(t, pool, cfFirst)
	if promoted.Status != "in_progress" || !holdsSlot(t, pool, cfFirst) || architectStarts(t, pool, cfFirst) != 1 {
		t.Fatalf("the child the later pass promoted = %#v, want it in progress with its own slot and architect", promoted)
	}
	writes := statusWritesOf(t, pool, cfFirst)
	if len(writes) != 1 || writes[0].Status != "in_progress" || writes[0].ObservedStatus != "todo" {
		t.Fatalf("the status writes queued for the promoted child = %#v, want one in_progress over the todo it waited at", writes)
	}
}
