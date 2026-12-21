package main

import (
	"bytes"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// `envoy-dispatch refill-issue-list-times`, run through the command table the binary dispatches on,
// over a database whose issues were written with the triggers of issue_list_times disabled (a
// reopen, an update of updated_at and an insert) writes those three rows from issues, prints
// deleted=0 written=3 and exits 0, so every issue then has its own row at its own times; run again
// it writes nothing. An argument exits 2 and writes nothing.
//
// Base verdict: fails at the base commit, whose command table holds no refill-issue-list-times.
func TestTheRefillIssueListTimesCommandWritesBackWhatNoTriggerWrote(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	env := envGetter(map[string]string{"DATABASE_URL": database.Pool.Config().ConnString()})
	run := func(args ...string) (int, string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := runSubcommand(ctx, append([]string{"refill-issue-list-times"}, args...), env, &stdout, &stderr)
		return code, stdout.String() + stderr.String()
	}
	// mismatches counts the issues whose row of issue_list_times is missing or holds other times,
	// and the rows whose issue is gone.
	mismatches := func() int {
		t.Helper()
		var n int
		if err := database.Pool.QueryRow(ctx, `
			select count(*)::int
			from issues i full join issue_list_times l on l.key = i.key
			where i.key is null or l.key is null or l.updated_at <> i.updated_at or l.closed_at is distinct from i.closed_at`).Scan(&n); err != nil {
			t.Fatalf("compare issue_list_times with issues: %v", err)
		}
		return n
	}
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('RA', 'Refill A', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank, updated_at, status, closed_at)
		 values ('RA-1', 'RA', 1, 'RA-1', '{"kind":"user","id":"alice"}', 'rRA-1', now() - interval '2 days', 'done', now() - interval '2 days'),
		        ('RA-2', 'RA', 2, 'RA-2', '{"kind":"user","id":"alice"}', 'rRA-2', now() - interval '1 day', 'todo', null)`,
		`alter table issues disable trigger issues_issue_list_times_insert, disable trigger issues_issue_list_times_update`,
		`update issues set status = 'todo', closed_at = null, updated_at = now() where key = 'RA-1'`,
		`update issues set updated_at = updated_at + interval '1 hour' where key = 'RA-2'`,
		`insert into issues (key, project_key, number, title, created_by, rank, updated_at, status)
		 values ('RA-3', 'RA', 3, 'RA-3', '{"kind":"user","id":"alice"}', 'rRA-3', now(), 'todo')`,
		`alter table issues enable trigger issues_issue_list_times_insert, enable trigger issues_issue_list_times_update`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if n := mismatches(); n != 3 {
		t.Fatalf("before the refill %d issues disagree with issue_list_times, want the 3 the triggers missed", n)
	}

	if code, out := run("again"); code != 2 || mismatches() != 3 {
		t.Fatalf("refill-issue-list-times with an argument exited %d (%q), want 2 and nothing written", code, out)
	}
	if code, out := run(); code != 0 || out != "refill-issue-list-times: deleted=0 written=3\n" {
		t.Fatalf("refill-issue-list-times exited %d printing %q, want 0 and deleted=0 written=3", code, out)
	}
	if n := mismatches(); n != 0 {
		t.Fatalf("after refill-issue-list-times %d issues disagree with issue_list_times", n)
	}
	if code, out := run(); code != 0 || out != "refill-issue-list-times: deleted=0 written=0\n" {
		t.Fatalf("a second refill-issue-list-times exited %d printing %q, want 0 and nothing written", code, out)
	}
}
