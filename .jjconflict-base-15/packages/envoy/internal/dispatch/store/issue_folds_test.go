package store

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

const issueFoldsVersion = 20261224090108

func readTimeFold(column string) string {
	return `(case when octet_length(` + column + `) = char_length(` + column + `)
		then lower(` + column + ` collate "C") collate "default"
		else lower(` + column + ` collate "und-x-icu") collate "default" end)`
}

func TestIssueFoldsHoldEveryIssuesReadTimeFoldThroughEachWrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, migrationBefore(t, issueFoldsVersion))
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := store.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	exec(`insert into projects (key, name, default_assignee, next_number) values ('FOLD', 'Folds', 'alice', 9), ('MOVE', 'Moves', 'alice', 9)`)
	titles := []string{"İstanbul ships", "ΟΔΟΣ plans", "Plain ascii plan", "Straße und Ünïcode", "\u212A scale", "GROẞE", `50% under_score back\slash`}
	var rows [][]any
	for index, title := range titles {
		number := index + 1
		rows = append(rows, []any{fmt.Sprintf("FOLD-%d", number), "FOLD", number, title, "todo", `{"kind":"user","id":"alice"}`, fmt.Sprintf("%07d", number)})
	}
	if _, err := store.Pool.CopyFrom(ctx, pgx.Identifier{"issues"}, []string{"key", "project_key", "number", "title", "status", "created_by", "rank"}, pgx.CopyFromRows(rows)); err != nil {
		t.Fatalf("copy the issues: %v", err)
	}
	if err := store.migrate(ctx, migrationsThrough(t, issueFoldsVersion)); err != nil {
		t.Fatalf("apply %d: %v", issueFoldsVersion, err)
	}

	exact := func(after string, want int) {
		t.Helper()
		mismatches, err := store.Pool.Query(ctx, `
			select coalesce(i.key, f.key), i.key is not null, f.key is not null,
			       coalesce(f.project_key, ''), coalesce(f.key_folded, ''), coalesce(f.title_folded, ''),
			       coalesce(i.project_key, ''), coalesce(`+readTimeFold("i.key")+`, ''), coalesce(`+readTimeFold("i.title")+`, '')
			from issues i full join issue_folds f on f.key = i.key
			where i.key is null or f.key is null
			   or f.project_key is distinct from i.project_key
			   or f.key_folded is distinct from `+readTimeFold("i.key")+`
			   or f.title_folded is distinct from `+readTimeFold("i.title"))
		if err != nil {
			t.Fatalf("after %s: compare the folds: %v", after, err)
		}
		var problems []string
		for mismatches.Next() {
			var key, project, keyFolded, titleFolded, wantProject, wantKey, wantTitle string
			var issue, fold bool
			if err := mismatches.Scan(&key, &issue, &fold, &project, &keyFolded, &titleFolded, &wantProject, &wantKey, &wantTitle); err != nil {
				t.Fatalf("after %s: read a mismatch: %v", after, err)
			}
			problems = append(problems, fmt.Sprintf("%s (issue %t, fold %t): (%q, %q, %q), want (%q, %q, %q)",
				key, issue, fold, project, keyFolded, titleFolded, wantProject, wantKey, wantTitle))
		}
		if err := mismatches.Err(); err != nil {
			t.Fatalf("after %s: compare the folds: %v", after, err)
		}
		if len(problems) > 0 {
			t.Fatalf("after %s, issue_folds differs from a fresh fold of issues:\n%s", after, strings.Join(problems, "\n"))
		}
		var held int
		if err := store.Pool.QueryRow(ctx, `select count(*) from issue_folds`).Scan(&held); err != nil {
			t.Fatal(err)
		}
		if held != want {
			t.Fatalf("after %s, issue_folds holds %d rows, want %d", after, held, want)
		}
	}
	exact("the migration's fill", len(titles))

	foldVersion := func(key string) string {
		t.Helper()
		var xmin string
		if err := store.Pool.QueryRow(ctx, `select xmin::text from issue_folds where key = $1`, key).Scan(&xmin); err != nil {
			t.Fatalf("read the fold of %s: %v", key, err)
		}
		return xmin
	}
	unwritten := foldVersion("FOLD-3")
	exec(`update issues set last_seq = last_seq + 1 where key = 'FOLD-3'`)
	exec(`update issues set title = title, key = key, project_key = project_key where key = 'FOLD-3'`)
	if after := foldVersion("FOLD-3"); after != unwritten {
		t.Fatalf("an append and an update that leaves the key, title and project as they were rewrote FOLD-3's fold (xmin %s, then %s)", unwritten, after)
	}

	for _, write := range []struct {
		name, statement string
		rows            int
	}{
		{"an insert", `insert into issues (key, project_key, number, title, status, created_by, rank)
			values ('FOLD-8', 'FOLD', 8, 'ΣΊΣΥΦΟΣ', 'todo', '{"kind":"user","id":"alice"}', '0000008')`, 8},
		{"a rename", `update issues set title = 'Éclair İ' where key = 'FOLD-3'`, 8},
		{"a rename of several issues in one statement", `update issues set title = upper(title) || ' Ⅻ' where number in (1, 2, 4)`, 8},
		{"a change of project alone", `update issues set project_key = 'MOVE' where key = 'FOLD-6'`, 8},
		{"a delete", `delete from issues where key = 'FOLD-7'`, 7},
	} {
		exec(write.statement)
		exact(write.name, write.rows)
	}

	tx, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`set local session_replication_role = replica`,
		`update issues set key = 'MOVE-1', project_key = 'MOVE', number = 1 where key = 'FOLD-5'`,
		`insert into issues (key, project_key, number, title, status, created_by, rank)
			values ('MOVE-2', 'MOVE', 2, 'Replica write', 'todo', '{"kind":"user","id":"alice"}', '0000009')`,
		`update issues set title = 'Replica rename' where key = 'FOLD-1'`,
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	exact("a move between projects whose key changes, an insert and a rename, under session_replication_role = replica, which no foreign key checks", 8)

	exec(`truncate table issues cascade`)
	exact("a truncate of issues", 0)
}
