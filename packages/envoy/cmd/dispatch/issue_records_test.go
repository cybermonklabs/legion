package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// envoy-dispatch issue-records prints the records of the projects it names on stdout, a count of
// each record on stderr, and exits 0; a key no project holds and a --since that is no RFC 3339 time
// exit 2 with nothing on stdout.
func TestIssueRecordsCommandPrintsTheNamedProjectsRecords(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('REC', 'Records', 'alice');
		insert into issues (key, project_key, number, title, status, created_by, rank)
			values ('REC-1', 'REC', 1, 'One', 'todo', '{"kind":"user","id":"alice"}', 'U');
		insert into events (issue_key, seq, type, actor, payload, notify, created_at) values
			('REC-1', 1, 'issue.created', '{"kind":"user","id":"alice"}', '{"key":"REC-1","status":"todo"}', false, '2026-12-17T08:00:00Z');
	`); err != nil {
		t.Fatalf("seed a project, an issue and its event: %v", err)
	}
	env := envGetter(map[string]string{"DATABASE_URL": database.Pool.Config().ConnString()})
	run := func(args ...string) (int, string, string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := runSubcommand(ctx, append([]string{"issue-records"}, args...), env, &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}

	code, out, errs := run("--project", "REC")
	if code != 0 {
		t.Fatalf("issue-records --project REC: exit %d, want 0:\n%s", code, errs)
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], `{"record":"project","key":"REC","visibility":"public"}`) ||
		!strings.Contains(lines[1], `"record":"event"`) || !strings.Contains(lines[1], `"issue_key":"REC-1"`) {
		t.Errorf("issue-records --project REC printed %q, want REC's project line and REC-1's one event", out)
	}
	if !strings.Contains(errs, "1 projects, 1 issues, 1 events, 0 handoffs, 0 step runs") {
		t.Errorf("issue-records --project REC wrote %q on stderr, want the count of each record", errs)
	}

	for _, args := range [][]string{{"--project", "NONE"}, {"--project", "REC", "--since", "yesterday"}, {"REC"}} {
		if code, out, errs := run(args...); code != 2 || out != "" {
			t.Errorf("issue-records %v: exit %d, stdout %q, stderr %q; want exit 2 and nothing on stdout", args, code, out, errs)
		}
	}
}

// Without DATABASE_URL, issue-records refuses to run: exit 1, nothing on stdout, and the setting
// named on stderr. An empty value is no value.
func TestIssueRecordsRefusesToRunWithoutDATABASE_URL(t *testing.T) {
	for _, env := range []map[string]string{{}, {"DATABASE_URL": "  "}} {
		var stdout, stderr bytes.Buffer
		code := runSubcommand(context.Background(), []string{"issue-records", "--project", "REC"}, envGetter(env), &stdout, &stderr)
		if code != 1 || stdout.Len() != 0 || stderr.String() != "issue-records: DATABASE_URL is required\n" {
			t.Errorf("issue-records with the settings %v: exit %d, stdout %q, stderr %q; want exit 1, nothing on stdout and %q on stderr",
				env, code, stdout.String(), stderr.String(), "issue-records: DATABASE_URL is required\n")
		}
	}
}
