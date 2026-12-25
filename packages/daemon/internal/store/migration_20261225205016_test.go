package store

import "testing"

const podHoldsRemovedVersion = 20261225205016

func TestTheUpgradeDropsTheHoldsOfTheRetiredPodPass(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, podHoldsRemovedVersion-1)
	execAll(t, st,
		`insert into issues (key, tree, project, parent, title, phase, generation, tree_generation, status, rank, last_dispatch_seq) values
		('LEGION-100', 'LEGION-100', 'LEGION', null, 'Running tree', 'implementing', 2, 17, 'in_progress', 'A', 1)`,
		`insert into pod_holds (project, issue, reason, detail, first_at, at, passes) values
		('LEGION', 'LEGION-100', 'background_work', 'async-job', now(), now(), 4)`)

	var standing int
	if err := st.Pool().QueryRow(t.Context(),
		`select count(*) from pod_holds where project = 'LEGION' and not ended`).Scan(&standing); err != nil {
		t.Fatalf("read the standing pod holds before the upgrade: %v", err)
	}
	if standing != 1 {
		t.Fatalf("before the upgrade the store holds %d standing pod holds, want the one an earlier release wrote: "+
			"the upgrade would drop a record no reader of this release could end", standing)
	}

	migrateThrough(t, st, podHoldsRemovedVersion)

	var present bool
	if err := st.Pool().QueryRow(t.Context(), `select to_regclass('pod_holds') is not null`).Scan(&present); err != nil {
		t.Fatalf("read whether the holds of the retired pod pass are still there: %v", err)
	}
	if present {
		t.Fatal("after the upgrade the database still holds pod_holds, want the retired pod pass's table gone with its rows")
	}
}
