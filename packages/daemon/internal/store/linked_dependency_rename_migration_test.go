package store

import "testing"

func TestLinkedDependencyMigrationCarriesPersistedConfirmedRenames(t *testing.T) {
	t.Parallel()
	const version = 20261226013547
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, version-1)
	if _, err := st.Pool().Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-1', 'LEGION-1', 'LEGION', 'retained marker', 'done', 1, 'backlog', 'A', 4),
		       ('OTHER-1', 'OTHER-1', 'OTHER', 'separate project', 'done', 1, 'backlog', 'A', 4);
		insert into flow_repo_renames (project, old_repo, current_repo)
		values ('LEGION', 'acme/first', 'acme/second'), ('LEGION', 'acme/second', 'acme/third');
		insert into pull_request_merge_dependencies (issue, repo, number)
		values ('LEGION-1', 'acme/first', 42), ('OTHER-1', 'acme/first', 42)`); err != nil {
		t.Fatal(err)
	}
	if applied, err := st.Migrate(ctx); err != nil || applied != 1 {
		t.Fatalf("apply the linked dependency migration: %d migrations, %v", applied, err)
	}
	var old, middle, latest, acrossProjects bool
	err := st.Pool().QueryRow(ctx, `select
		exists (select 1 from pull_request_merge_dependencies where issue = 'LEGION-1' and repo = 'acme/first' and number = 42),
		exists (select 1 from pull_request_merge_dependencies where issue = 'LEGION-1' and repo = 'acme/second' and number = 42),
		exists (select 1 from pull_request_merge_dependencies where issue = 'LEGION-1' and repo = 'acme/third' and number = 42),
		exists (select 1 from pull_request_merge_dependencies where issue = 'OTHER-1' and repo = 'acme/third' and number = 42)`).Scan(&old, &middle, &latest, &acrossProjects)
	if err != nil || !old || !middle || !latest || acrossProjects {
		t.Fatalf("migrated markers for #42: original %t, prior destination %t, current destination %t, separate project %t, %v", old, middle, latest, acrossProjects, err)
	}
}
