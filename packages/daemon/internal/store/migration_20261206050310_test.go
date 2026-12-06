package store

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// gateRunVersion is the version of the migration this file tests, the newest of this release.
const gateRunVersion = migrations.GateRun

// gateRunRelease names the release whose way back the migration's header carries, as a failure to
// read that block names it.
const gateRunRelease = "the release that counts design news on the gate's run"

// The migration has design_news_counts read the gate root's tree_generation, so an item rendered
// for a member under a gate root whose next change raised the root's generation alone still
// counts, and so does an item rendered for the root's own architect on the root at its gate run
// (daemon's newsRun); its way back puts back the rule that read the generations of the issue and
// the root and deletes its version row. The negative controls are the store before the migration
// and the store after its way back, where neither item counts; the roll forward counts both again.
// A holder's item on the root at the gate run is the control of the audience: the rule reads the
// gate run as the issue's run for the root's architect alone, so that item counts at no point.
func TestTheGateRunMigrationCountsNewsOnTheRootsGateRun(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := emptyStore(t)
	migrateThrough(t, store, gateRunVersion-1)
	execAll(t, store, `insert into issues (key,tree,project,title,phase,generation,tree_generation,status,rank,last_dispatch_seq)
		values ('ACME-1','ACME-1','ACME','gate root after its next change','implementing',2,1,'in_progress','B',1),
		       ('ACME-2','ACME-1','ACME','member','implementing',1,1,'in_progress','B',1)`)
	const carried = `{"items": [` +
		`{"issue": "ACME-2", "audience": "implementer", "agent": "", "step": "spec", "from": 1, "to": 2, "generation": 1, "tree_generation": 1, "root": "ACME-1"},` +
		`{"issue": "ACME-1", "audience": "architect", "agent": "", "step": "spec", "from": 1, "to": 2, "generation": 1, "tree_generation": 1, "root": "ACME-1"},` +
		`{"issue": "ACME-1", "audience": "holder", "agent": "", "step": "spec", "from": 1, "to": 2, "generation": 1, "tree_generation": 1, "root": "ACME-1"}]}`
	credits := func() []string {
		t.Helper()
		return rowsAsText(t, store, `select issue || ' ' || audience from design_news_credits_under('`+carried+`'::jsonb, null) order by 1`)
	}
	member := []string{"ACME-1 architect", "ACME-2 implementer"}
	if got := credits(); len(got) != 0 {
		t.Fatalf("credits before the migration = %v, want none: the rule read the root's generation, 2", got)
	}
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if got := credits(); !slices.Equal(got, member) {
		t.Fatalf("credits after the migration = %v, want %v: the root's gate run is still 1, and only its architect reads it as its run", got, member)
	}
	conn := openWayBackConn(t, store)
	for run := range 2 {
		if _, err := conn.run(t, wayBackOf(t, gateRunVersion, gateRunRelease), ""); err != nil {
			t.Fatalf("way back of the gate run, run %d: %v", run+1, err)
		}
	}
	if got := credits(); len(got) != 0 {
		t.Fatalf("credits after the way back = %v, want none", got)
	}
	if got := rowsAsText(t, store, `select count(*)::text from schema_version where version = $1`, gateRunVersion); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("schema_version rows of %d after the way back = %v, want none", gateRunVersion, got)
	}
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("roll forward: %v", err)
	}
	if got := credits(); !slices.Equal(got, member) {
		t.Fatalf("credits after the roll forward = %v, want %v", got, member)
	}
}
