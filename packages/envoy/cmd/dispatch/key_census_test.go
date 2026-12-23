package main

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestKeyCensusReportsAStoredKeyThatDisagreesWithItsIssue(t *testing.T) {
	ctx := t.Context()
	database := storetest.Open(t)
	env := envGetter(map[string]string{"DATABASE_URL": database.Pool.Config().ConnString()})
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('KCS', 'Key census', 'alice');
		insert into issues (key, project_key, number, title, status, created_by, rank)
			values ('KCS-1', 'KCS', 1, 'One', 'todo', '{"kind":"user","id":"alice"}', 'U');
		insert into issue_sessions (issue_key, session_id, first_at) values ('KCS-1', 'ses_census', now());
	`); err != nil {
		t.Fatalf("seed an issue and a session: %v", err)
	}
	if err := store.FillKeys(ctx, database, slog.Default()); err != nil {
		t.Fatalf("finish the key fills: %v", err)
	}
	run := func(args ...string) (int, string, string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := runSubcommand(ctx, append([]string{"key-census"}, args...), env, &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}
	if code, out, errs := run("--count", "issue_sessions"); code != 0 || out != "issue_sessions\t1\n" {
		t.Fatalf("key-census --count issue_sessions: exit %d, stdout %q, stderr %q; want one row", code, out, errs)
	}
	if code, out, errs := run(); code != 0 || !strings.Contains(out, "\nissue_sessions\t0\t") {
		t.Fatalf("key-census with a correct key: exit %d, stdout %q, stderr %q; want no differing rows", code, out, errs)
	}

	// The key trigger derives from issue_key; a direct write to the stored key bypasses it.
	if _, err := database.Pool.Exec(ctx, `update issue_sessions set project_key = 'STALE' where issue_key = 'KCS-1' and session_id = 'ses_census'`); err != nil {
		t.Fatalf("give the session row a stale key: %v", err)
	}
	if code, out, errs := run(); code != 1 || !strings.Contains(out, "\nissue_sessions\t1\t") {
		t.Fatalf("key-census with a stale key: exit %d, stdout %q, stderr %q; want exit 1 naming one differing row", code, out, errs)
	}
	var kept string
	if err := database.Pool.QueryRow(ctx, `select project_key from issue_sessions where issue_key = 'KCS-1' and session_id = 'ses_census'`).Scan(&kept); err != nil || kept != "STALE" {
		t.Fatalf("session key after the census = %q, %v; want the same stale key", kept, err)
	}
}

func TestKeyCensusUsageNamesTheCountForm(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if code := runSubcommand(t.Context(), []string{"key-census", "--help"}, envGetter(nil), &stdout, &stderr); code != 2 ||
		stdout.Len() != 0 || !strings.Contains(stderr.String(), "envoy-dispatch key-census --count <table>") {
		t.Errorf("key-census --help: exit %d, stdout %q, stderr %q; want usage with the count form", code, stdout.String(), stderr.String())
	}
}
