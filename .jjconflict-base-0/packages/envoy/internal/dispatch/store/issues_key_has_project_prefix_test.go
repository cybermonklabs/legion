package store

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgerrcode"
)

const issuesKeyHasProjectPrefixVersion = 20261225135946

// TestTheDatabaseRefusesAnIssueKeyOutsideItsProject holds the key-prefix rule in the database. The
// migration refuses to finish while a stored issue's key does not begin with its project's key.
// Once it stands, every update that would leave such a key is refused with check_violation, in
// each form a code rule over SQL text can miss: a comment, a dollar-quoted string, a quoted table,
// a quoted alias, the PATCH builder's quoted column, the row form and a write under
// session_replication_role = replica. Updates that keep the rule pass: one that names both columns
// and leaves them, and one that moves a key's project to the project its key names. An insert is
// not judged, since the create path makes the key there; an issue's key cannot move, since other
// tables' foreign keys hold it.
func TestTheDatabaseRefusesAnIssueKeyOutsideItsProject(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, migrationBefore(t, issuesKeyHasProjectPrefixVersion))
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := store.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	refused := func(err error) bool {
		state := ReadSQLState(err)
		return state.Is(pgerrcode.CheckViolation) && state.PgError().ConstraintName == "issues_key_has_project_prefix"
	}
	exec(`insert into projects (key, name, default_assignee, next_number) values ('KEEP', 'Keep', 'alice', 20), ('MOVE', 'Moves', 'alice', 20)`)
	exec(`insert into issues (key, project_key, number, title, created_by, rank) values
		('KEEP-1', 'KEEP', 1, 'Kept', '{"kind":"user","id":"alice"}', 'a'),
		('MOVE-1', 'KEEP', 2, 'Stored under another project', '{"kind":"user","id":"alice"}', 'b')`)
	if err := store.migrate(ctx, migrationsThrough(t, issuesKeyHasProjectPrefixVersion)); !refused(err) {
		t.Fatalf("apply %d over a stored issue outside its project: %v, want check_violation on issues_key_has_project_prefix", issuesKeyHasProjectPrefixVersion, err)
	}
	exec(`delete from issues where key = 'MOVE-1'`)
	if err := store.migrate(ctx, migrationsThrough(t, issuesKeyHasProjectPrefixVersion)); err != nil {
		t.Fatalf("apply %d: %v", issuesKeyHasProjectPrefixVersion, err)
	}

	for _, write := range []struct {
		name       string
		statements []string
	}{
		{"a block comment before the column", []string{`update issues set /* move */ project_key = 'MOVE' where key = 'KEEP-1'`}},
		{"a line comment before the column", []string{"update issues set -- move\n\tproject_key = 'MOVE' where key = 'KEEP-1'"}},
		{"a dollar-quoted string before the column", []string{`update issues set title = $$/*$$, project_key = 'MOVE' where key = 'KEEP-1'`}},
		{"a quoted table", []string{`update "issues" set key = 'MOVE-9' where key = 'KEEP-1'`}},
		{"a quoted alias", []string{`update issues as "i" set project_key = 'MOVE' where "i".key = 'KEEP-1'`}},
		{"the PATCH builder's quoted column", []string{`update issues set title = 'Moved', "project_key" = 'MOVE' where key = 'KEEP-1'`}},
		{"the row form", []string{`update issues set (title, project_key) = ('Moved', 'MOVE') where key = 'KEEP-1'`}},
		{"a write under session_replication_role = replica", []string{
			`set local session_replication_role = replica`,
			`update issues set key = 'MOVE-9' where key = 'KEEP-1'`,
		}},
	} {
		t.Run(write.name, func(t *testing.T) {
			tx, err := store.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			for index, statement := range write.statements {
				_, err := tx.Exec(ctx, statement)
				if index < len(write.statements)-1 {
					if err != nil {
						t.Fatalf("%s: %v", statement, err)
					}
					continue
				}
				if !refused(err) {
					t.Fatalf("%s: %v, want check_violation on issues_key_has_project_prefix", statement, err)
				}
			}
		})
	}

	exec(`update issues set title = 'Retitled' where key = 'KEEP-1'`)
	exec(`update issues set key = key, project_key = project_key where key = 'KEEP-1'`)
	exec(`insert into issues (key, project_key, number, title, created_by, rank) values ('MOVE-2', 'KEEP', 2, 'Inserted under another project', '{"kind":"user","id":"alice"}', 'd')`)
	exec(`update issues set project_key = 'MOVE', title = 'Moved' where key = 'MOVE-2'`)
	var kept []string
	if err := store.Pool.QueryRow(ctx, `select array_agg(key || ' ' || project_key || ' ' || title order by key) from issues`).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	if want := []string{"KEEP-1 KEEP Retitled", "MOVE-2 MOVE Moved"}; !slices.Equal(kept, want) {
		t.Fatalf("after the updates that keep the rule, issues hold %v, want %v", kept, want)
	}
}
