package store

import (
	"slices"
	"testing"
)

func TestAProductionCheckKeepsItsOldLookAcrossTheWorkerMigration(t *testing.T) {
	t.Parallel()
	const version = 20261222053618
	st := emptyStore(t)
	migrateThrough(t, st, version-1)
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq,
		repo, github_repo, default_branch) values
		('LEGION-208', 'LEGION-208', 'LEGION', 'Check a merge', 'verifying', 1, 'testing', 'A', 1, 'acme/widgets', 'acme/widgets', 'main')`,
		`insert into production_checks (issue, tree, project, repo, pr_number, merge_sha, role, opened_at, bound_at, looks, look_open)
		 values ('LEGION-208', 'LEGION-208', 'LEGION', 'acme/widgets', 42, 'merged', 'tester', now(), now()+interval '1 hour', 2, true)`)
	applyVersion(t, st, version)
	if got := rowsAsText(t, st, `select concat_ws('/', merge_sha, looks, look_open::text, worker) from production_checks`); !slices.Equal(got, []string{"merged/2/true/"}) {
		t.Fatalf("the migrated check is %q, want the old open look with no assigned claim", got)
	}
	runTheWaysBack(t, openWayBackConn(t, st), version-1, version)
	if got := rowsAsText(t, st, `select concat_ws('/', merge_sha, looks, look_open::text) from production_checks`); !slices.Equal(got, []string{"merged/2/true"}) {
		t.Fatalf("the way back left %q, want the same old look", got)
	}
}
