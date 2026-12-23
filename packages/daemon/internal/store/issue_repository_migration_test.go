package store

import (
	"context"
	"testing"
)

func TestIssuesPredating0047MigrateWithNoRepository(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	ctx := context.Background()
	migrateThrough(t, store, 46)
	if _, err := store.Pool().Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-208', 'LEGION-208', 'LEGION', 'root', 'planning', 1, 'in_progress', 'A', 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var repo, branch string
	if err := store.Pool().QueryRow(ctx, `select repo, default_branch from issues where key = 'LEGION-208'`).Scan(&repo, &branch); err != nil {
		t.Fatal(err)
	}
	if repo != "" || branch != "" {
		t.Fatalf("migrated record carries repo=%q default_branch=%q, want both empty", repo, branch)
	}
	var notes int
	if err := store.Pool().QueryRow(ctx, `select count(*) from repo_notes`).Scan(&notes); err != nil || notes != 0 {
		t.Fatalf("repo_notes = %d, %v; want an empty table", notes, err)
	}
}

func TestIssuesPredating0048MigrateWithNoGitHubSpelling(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	ctx := context.Background()
	migrateThrough(t, store, 47)
	if _, err := store.Pool().Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, repo, default_branch)
		values ('LEGION-208', 'LEGION-208', 'LEGION', 'root', 'planning', 1, 'in_progress', 'A', 1, 'acme/widgets', 'main')`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var repo, github string
	if err := store.Pool().QueryRow(ctx, `select repo, github_repo from issues where key = 'LEGION-208'`).Scan(&repo, &github); err != nil {
		t.Fatal(err)
	}
	if repo != "acme/widgets" || github != "" {
		t.Fatalf("migrated record carries repo=%q github_repo=%q, want the record's own and no GitHub spelling", repo, github)
	}
}
