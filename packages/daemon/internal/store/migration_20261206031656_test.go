package store

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

const nextChangeFollowsRepoVersion = 20261206031656

const nextChangeFollowsRepoRelease = "the repository of the merge a next change follows, of the pull requests by repository and number"

func TestTheWayBackOfTheNextChangeFollowsRepoMigrationDropsTheColumn(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := emptyStore(t)
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if _, err := store.Pool().Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, repo, github_repo,
		next_change_follows, next_change_follows_repo, next_change, merge_number, merge_head, merge_base, merge_repo,
		next_change_start_number, next_change_start_base, next_change_start_head)
		values ('LEGION-208', 'LEGION-208', 'LEGION', 'the issue', 'reviewing', 1, 'needs_review', 'A', 1, 'acme/widgets', 'Acme/Widgets',
		7, 'acme/gadgets', 1, 7, 'head-7', 'main', 'acme/widgets', 9, 'release', 'head-9')`); err != nil {
		t.Fatalf("seed LEGION-208: %v", err)
	}

	block := wayBackOf(t, nextChangeFollowsRepoVersion, nextChangeFollowsRepoRelease)
	for _, run := range []string{"the way back", "the way back again"} {
		if _, err := store.Pool().Exec(ctx, block); err != nil {
			t.Fatalf("run %s: %v", run, err)
		}
	}
	if shape := columnShape(t, store, "issues", "next_change_follows_repo"); shape != "" {
		t.Fatalf("issues.next_change_follows_repo after the way back = %s, want it dropped", shape)
	}
	for _, column := range []string{"next_change_start_number", "next_change_start_base", "next_change_start_head"} {
		if shape := columnShape(t, store, "issues", column); shape != "" {
			t.Fatalf("issues.%s after the way back = %s, want it dropped", column, shape)
		}
	}
	if got := rowsAsText(t, store, `select key || ' ' || next_change_follows from issues where next_change_follows is not null`); !slices.Equal(got,
		[]string{"LEGION-208 7"}) {
		t.Fatalf("the merges the next changes follow after the way back = %q, want LEGION-208's #7 kept: the release before reads the number", got)
	}
	if got := rowsAsText(t, store, `select count(*)::text from schema_version where version = $1`, nextChangeFollowsRepoVersion); got[0] != "0" {
		t.Fatalf("schema_version rows of %d after the way back = %s, want none", nextChangeFollowsRepoVersion, got[0])
	}

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("roll forward after the way back: %v", err)
	}
	if got, want := rowsAsText(t, store, `select key || ' ' || next_change_follows || ' ' || coalesce(next_change_follows_repo, '-')
		from issues where next_change_follows is not null`), []string{"LEGION-208 7 Acme/Widgets"}; !slices.Equal(got, want) {
		t.Fatalf("the merges the next changes follow after the roll-forward = %q, want %q: the number beside its issue's own repository", got, want)
	}
	if got, want := rowsAsText(t, store, `select key || ' ' || next_change_start_number || ' ' || next_change_start_base || ' ' || next_change_start_head
		from issues where next_change_start_number is not null`), []string{"LEGION-208 7 main head-7"}; !slices.Equal(got, want) {
		t.Fatalf("the start merges of the open next changes after the roll-forward = %q, want %q: the snapshot of the issue's own repository", got, want)
	}
}

func TestTheNextChangeFollowsRepoMigrationNamesTheRepositoryOfTheMergeEachNextChangeFollows(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, nextChangeFollowsRepoVersion-1)
	if _, err := store.Pool().Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq,
		repo, github_repo, default_branch, next_change, next_change_follows, merge_number, merge_repo)
		values ('LEGION-208', 'LEGION-208', 'LEGION', 'a change', 'implementing', 2, 'in_progress', 'A', 1, 'acme/widgets', 'Acme/Widgets', 'main',
			2, 41, 41, 'Acme/Widgets'),
		('LEGION-209', 'LEGION-209', 'LEGION', 'an older change', 'implementing', 3, 'in_progress', 'B', 1, 'acme/gadgets', '', 'main',
			null, 7, 7, 'acme/gadgets'),
		('LEGION-210', 'LEGION-210', 'LEGION', 'no change', 'implementing', 1, 'in_progress', 'C', 1, 'acme/widgets', 'acme/widgets', 'main',
			null, null, null, null)`); err != nil {
		t.Fatalf("seed the issues of the release before: %v", err)
	}

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if got, want := rowsAsText(t, store, `select key || ' ' || coalesce(next_change_follows::text, '-') || ' ' || coalesce(next_change_follows_repo, '-')
		from issues order by key`), []string{"LEGION-208 41 Acme/Widgets", "LEGION-209 7 acme/gadgets", "LEGION-210 - -"}; !slices.Equal(got, want) {
		t.Fatalf("the merges the next changes follow after the migration = %q, want %q: each number beside its issue's own repository", got, want)
	}
	var issue *record.Issue
	if err := Transact(ctx, store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issue, err = record.NewStore().Issue(ctx, tx, "LEGION-208")
		return err
	}); err != nil {
		t.Fatalf("read LEGION-208 after the migration: %v", err)
	}
	if issue == nil || issue.NextChangeFollows != 41 || issue.NextChangeFollowsRepo != "Acme/Widgets" {
		t.Fatalf("LEGION-208 after the migration = %+v, want its change following Acme/Widgets#41", issue)
	}
}
