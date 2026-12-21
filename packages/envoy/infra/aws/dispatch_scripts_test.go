package aws

import (
	"strings"
	"testing"
)

// TestTheRestoreEndsByMarkingEveryIssue holds the restore task's script to the issue backlink
// count's repair after a restore: pg_restore loads every table's rows before it makes the
// triggers, so no row it loads marks a count, and the psql right after the one the restore pipes
// into marks every issue for counting again, where the restored schema holds the function.
func TestTheRestoreEndsByMarkingEveryIssue(t *testing.T) {
	const restore = "--command='BEGIN' --command='DROP OWNED BY CURRENT_USER' --file=-\n"
	const mark = `psql "$DATABASE_URL" --quiet --set=ON_ERROR_STOP=1 --command="DO 'BEGIN IF ` +
		`to_regprocedure(''public.issue_backlink_mark_every_issue(text)'') IS NOT NULL THEN ` +
		`PERFORM public.issue_backlink_mark_every_issue(''restore''); END IF; END'"` + "\n"
	_, after, found := strings.Cut(restoreScript, restore)
	if !found {
		t.Fatalf("the restore script pipes pg_restore into no psql that ends %q:\n%s", restore, restoreScript)
	}
	if !strings.HasPrefix(after, mark) {
		t.Errorf("the restore script's next line after the restore is not the mark of every issue\n%s\nit is\n%s", mark, after)
	}
}
