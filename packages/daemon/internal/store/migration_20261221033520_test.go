package store

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

// closeCommentsVersion is the version of the migration this file tests.
const closeCommentsVersion = 20261221033520

// 20261221033520 adds close_comments, a row for each comment a close of task pull requests writes
// (record's CloseComment): its key is a SHA-256 in hex, and it names an issue the store holds and
// goes with that issue. Its way back, the last paragraph of the migration's header
// (migrations.WayBack), drops the table and deletes the migration's version row, so the
// roll-forward makes the table again, empty.
func TestTheCloseCommentsTableComesAndItsWayBackLetsItComeAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	migrateThrough(t, st, closeCommentsVersion)
	issue := func(key string) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ($1, $1, 'LEGION', 'closes task pull requests', 'merging', 1, 'in_progress', 'A', 1)`, key); err != nil {
			t.Fatalf("insert issue %s: %v", key, err)
		}
	}
	insert := func(key, issue string) error {
		_, err := st.Pool().Exec(ctx, `insert into close_comments (key, issue, repo, number, body_digest, marker) values ($1, $2, 'acme/widgets', 1, $3, $4)`,
			key, issue, strings.Repeat("cd", 32), key[:16])
		return err
	}
	key := strings.Repeat("ab", 32)
	issue("LEGION-1")
	if err := insert(key, "LEGION-1"); err != nil {
		t.Fatalf("insert a close comment of LEGION-1: %v", err)
	}
	if err := insert(strings.Repeat("AB", 32), "LEGION-1"); err == nil {
		t.Fatal("a key in upper case was taken, want it refused: a key is lower-case hex")
	}
	if err := insert(strings.Repeat("cd", 32), "LEGION-2"); err == nil {
		t.Fatal("a close comment of an issue the store does not hold was taken, want it refused")
	}
	if _, err := st.Pool().Exec(ctx, `delete from issues where key = 'LEGION-1'`); err != nil {
		t.Fatalf("delete LEGION-1: %v", err)
	}
	if got := rowsAsText(t, st, `select count(*)::text from close_comments`); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("close comments after their issue was deleted = %v, want none", got)
	}

	if _, err := st.Pool().Exec(ctx, wayBackOf(t, closeCommentsVersion, "the release that keys the close comment")); err != nil {
		t.Fatalf("the way back: %v", err)
	}
	if got := rowsAsText(t, st, `select coalesce(to_regclass('close_comments')::text, 'none')`); !reflect.DeepEqual(got, []string{"none"}) {
		t.Fatalf("after the way back close_comments = %v, want no table", got)
	}
	migrateThrough(t, st, closeCommentsVersion)
	issue("LEGION-3")
	if err := insert(key, "LEGION-3"); err != nil {
		t.Fatalf("insert a close comment after the roll-forward: %v", err)
	}
}
