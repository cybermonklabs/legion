package store

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestTheCoreObligationConfigWayBackDropsOnlyItsProjectsConfigNotices(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	const root, other = "LEGION-820", "OTHER-820"
	config := func(issue string) record.Notice {
		return record.Notice{Kind: record.CoreObligationConfigNotice, Reason: "The deployment no longer defines the implementer model.",
			Obligation: &record.ObligationRef{Kind: "step", Subject: issue + "/default/2/implementer/1", Episode: 2}}
	}
	rows := []struct {
		issue   string
		payload record.OutboxPayload
		kept    bool
	}{
		{root, record.SuperviseRequest{Op: "start", Tree: root, Role: claim.RoleArchitect, Generation: 2}, true},
		{root, config(root), false},
		{other, config(other), true},
		{root, record.Notice{Kind: record.DesignGateOverdueNotice, Role: claim.RoleArchitect, TreeGeneration: 2, Reason: "The root is slow before its design gate."}, true},
		{root, record.Notice{Kind: "worker-died", Role: claim.RoleArchitect}, true},
		{root, record.ControllerNotice{Kind: record.CoreObligationControllerNotice, Reason: "The deployment no longer defines the implementer model.",
			Obligation: &record.ObligationRef{Kind: "step", Subject: root + "/default/2/implementer/1", Episode: 2}}, true},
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
	if _, err := st.Pool().Exec(ctx, procedureSQL(t, "core_obligation_config_way_back.sql", "LEGION")); err != nil {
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
