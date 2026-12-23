package main

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// envoy-dispatch search-items-restore, run as the binary runs it, after this build wrote a wide
// comment's row with an empty search: it exits 0 having written that row whole and recorded the
// restore done, and a second run finds nothing to do; -final-drain, with no process of this build in
// the fleet, queues nothing, the row being whole; -roll-forward clears the record. An argument, and
// both flags at once, are refused with exit 2.
func TestSearchItemsRestoreWritesTheEmptiedRowsWholeAndCanRunAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	var wide strings.Builder
	wide.WriteString("Quokka")
	for i := range 900 {
		fmt.Fprintf(&wide, " w%dx", i)
	}
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('REST', 'Restore', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank)
		 values ('REST-1', 'REST', 1, 'Plan', '{"kind":"user","id":"alice"}', '1')`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	if _, err := database.Pool.Exec(ctx, `insert into comments (issue_key, author, body) values ('REST-1', '{"kind":"user","id":"bob"}', $1)`,
		wide.String()); err != nil {
		t.Fatalf("seed a wide comment: %v", err)
	}
	for range 10 {
		taken, _, err := database.DrainSearchItemsQueue(ctx)
		if err != nil {
			t.Fatalf("drain the search items queue: %v", err)
		}
		if taken == 0 {
			break
		}
	}
	empty := func() int {
		t.Helper()
		var n int
		if err := database.Pool.QueryRow(ctx, `select count(*) from search_items where kind = 'comment' and length(search) = 0`).Scan(&n); err != nil {
			t.Fatalf("count the empty comment rows: %v", err)
		}
		return n
	}
	if empty() != 1 {
		t.Fatal("the wide comment's row does not hold an empty search: the fixture tests nothing")
	}
	run := func(args ...string) (int, string) {
		t.Helper()
		env := envGetter(map[string]string{"DATABASE_URL": database.Pool.Config().ConnString()})
		var stdout, stderr bytes.Buffer
		code := runSubcommand(t.Context(), append([]string{"search-items-restore"}, args...), env, &stdout, &stderr)
		return code, stdout.String() + stderr.String()
	}
	if code, out := run(); code != 0 || !strings.Contains(out, "search-items-restore: restored=1 done=true\n") {
		t.Fatalf("search-items-restore: exit %d, want exit 0 having restored the comment's row:\n%s", code, out)
	}
	if empty() != 0 {
		t.Error("after search-items-restore the wide comment's row still holds an empty search")
	}
	if code, out := run(); code != 0 || !strings.Contains(out, "search-items-restore: restored=0 done=true\n") {
		t.Fatalf("search-items-restore run again: exit %d, want exit 0 doing nothing:\n%s", code, out)
	}
	if code, out := run("-final-drain"); code != 0 || !strings.Contains(out, "search-items-restore: queued=0\n") {
		t.Fatalf("search-items-restore -final-drain: exit %d, want exit 0 queueing nothing:\n%s", code, out)
	}
	if code, out := run("-roll-forward"); code != 0 || !strings.Contains(out, "search-items-restore: cleared\n") {
		t.Fatalf("search-items-restore -roll-forward: exit %d, want exit 0 having cleared the record:\n%s", code, out)
	}
	for _, args := range [][]string{{"extra"}, {"-final-drain", "-roll-forward"}} {
		if code, out := run(args...); code != 2 {
			t.Errorf("search-items-restore %v: exit %d, want 2:\n%s", args, code, out)
		}
	}
}
