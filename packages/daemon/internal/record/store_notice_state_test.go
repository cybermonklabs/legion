package record

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TestNoticeReadAndDropAgreeOnRaisedCatchUps(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, records := migratedStore(t), NewStore()
	const issue, project = "LEGION-1", "LEGION"
	var queued [2]int64
	inTx(t, st, func(tx pgx.Tx) {
		putRoot(t, ctx, records, tx, issue)
		for i := range queued {
			row, err := NewOutboxRow(issue, Notice{Kind: "catch-up", Role: claim.RoleArchitect, Reason: "Read the tree",
				CatchUp: &CatchUp{Generation: 1, Launch: uint64(i + 1)}}, time.Now())
			must(t, err)
			queued[i], err = records.EnqueueID(ctx, tx, row)
			must(t, err)
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		before, err := NoticeRaised(ctx, tx, project, queued[0])
		must(t, err)
		if before {
			t.Fatal("the notice was raised before the project had any state")
		}
		_, err = LockNoticeState(ctx, tx, project)
		must(t, err)
		state, err := json.Marshal(NoticeRaises{Raised: []string{NoticeID(queued[0])}})
		must(t, err)
		must(t, SaveNoticeState(ctx, tx, project, state, 0))
	})
	inTx(t, st, func(tx pgx.Tx) {
		for i, id := range queued {
			raised, err := NoticeRaised(ctx, tx, project, id)
			must(t, err)
			if raised != (i == 0) {
				t.Fatalf("notice %d raised = %t; want only %d raised", id, raised, queued[0])
			}
		}
		dropped, err := records.DropCatchUps(ctx, tx, issue)
		must(t, err)
		if !slices.Equal(dropped, queued[1:]) {
			t.Fatalf("dropped rows %v; want only unraised notice %d", dropped, queued[1])
		}
		rows, err := NoticeOutboxRows(ctx, tx, queued[:])
		must(t, err)
		if len(rows) != 1 || rows[queued[0]].ID != queued[0] {
			t.Fatalf("the carrier rows are %+v; want only the original raised row %d", rows, queued[0])
		}
	})
}
