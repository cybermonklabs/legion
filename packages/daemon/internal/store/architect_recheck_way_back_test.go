package store

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestTheArchitectRecheckWayBackDropsOnlyMarkedRows(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	const root = "LEGION-820"
	start := record.SuperviseRequest{Op: "start", Tree: root, Role: claim.RoleArchitect, Generation: 2}
	recheck := start
	recheck.RecheckFailedLaunch = new(uint64(2))
	other := recheck
	other.Tree = "OTHER-820"
	rows := []struct {
		issue   string
		payload record.OutboxPayload
		kept    bool
	}{
		{root, start, true},
		{root, recheck, false},
		{other.Tree, other, true},
		{root, record.ControllerNotice{Kind: record.ArchitectStalledNotice, Role: claim.RoleArchitect, Reason: "The root architect claim failed."}, true},
		{root, record.MessagePost{Body: "The architect claim failed."}, true},
	}
	ids := make([]int64, len(rows))
	for i, fixture := range rows {
		row, err := record.NewOutboxRow(fixture.issue, fixture.payload, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		err = st.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, $2, $3, 0, $4, '') returning id`, row.Kind, row.Issue, row.Payload, row.NextAt).Scan(&ids[i])
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.Pool().Exec(ctx, procedureSQL(t, "architect_recheck_way_back.sql", "LEGION")); err != nil {
		t.Fatal(err)
	}
	for i, fixture := range rows {
		var found bool
		err := st.Pool().QueryRow(ctx, `select exists (select 1 from outbox where id = $1)`, ids[i]).Scan(&found)
		if err != nil || found != fixture.kept {
			t.Errorf("after rollback, row %T %+v remains = %t, %v; want %t", fixture.payload, fixture.payload, found, err, fixture.kept)
		}
	}
}
