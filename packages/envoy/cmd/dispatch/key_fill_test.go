package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestKeyFillCommandClearsTheStopThatItNames(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const stop = "the key fill would change more than keys: rows of issue_role_session_holders"
	if _, err := database.Pool.Exec(t.Context(), `update key_fill_control set paused = true, stopped_because = $1`, stop); err != nil {
		t.Fatal(err)
	}
	env := envGetter(map[string]string{"DATABASE_URL": database.Pool.Config().ConnString()})
	run := func(want int, says string, args ...string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		if code := runSubcommand(t.Context(), append([]string{"key-fill"}, args...), env, &stdout, &stderr); code != want || !strings.Contains(stdout.String()+stderr.String(), says) {
			t.Errorf("key-fill %q: exit %d with %q%q, want %d and %q", args, code, stdout.String(), stderr.String(), want, says)
		}
	}
	row := func() (read string) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), `select paused || '|' || coalesce(stopped_because, '') || '|' || coalesce(last_repair, '') from key_fill_control`).Scan(&read); err != nil {
			t.Fatal(err)
		}
		return read
	}

	run(2, keyFillUsage)
	run(2, keyFillUsage, "clear-stop", "--stop", stop)
	run(2, keyFillUsage, "clear-stop", "--repair", "the trigger is limited to its columns")
	run(1, stop, "clear-stop", "--stop", "another stop", "--repair", "the trigger is limited to its columns")
	if got := row(); got != "true|"+stop+"|" {
		t.Errorf("after commands that clear nothing the row reads %q", got)
	}
	run(0, "the fill stays paused", "clear-stop", "--stop", stop, "--repair", "the trigger is limited to its columns")
	if got, want := row(), "true||"+stop+"\nRepaired: the trigger is limited to its columns"; got != want {
		t.Errorf("after the command the row reads %q, want %q", got, want)
	}
	run(1, "the key fill has no stop", "clear-stop", "--stop", stop, "--repair", "again")
}

func TestKeyFillCommandNamesRowsThatLackTheProjectOfAnItem(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	exec := func(statement string) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	env := envGetter(map[string]string{"DATABASE_URL": database.Pool.Config().ConnString()})
	run := func(when string, want int, says ...string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := runSubcommand(t.Context(), []string{"key-fill", "named"}, env, &stdout, &stderr)
		for _, said := range says {
			if code != want || !strings.Contains(stdout.String()+stderr.String(), said) {
				t.Errorf("%s: exit %d with %q%q, want %d and %q", when, code, stdout.String(), stderr.String(), want, said)
			}
		}
	}
	if err := database.NameKeyFillSteps(t.Context()); err != nil {
		t.Fatal(err)
	}
	exec(`update key_fills set started_at = null, done_at = null`)
	run("before the fill has ended", keyFillNotYet, "nothing was searched, because the key fill of ")

	exec(`update key_fill_control set paused = false`)
	exec(`update key_fills set started_at = now(), done_at = now()`)
	run("with nothing to read", 1, "no row names an item of a project, so nothing is proven")
	exec(`insert into projects (key, name, default_assignee) values ('ALPHA', 'Alpha', 'alice'), ('BETA', 'Beta', 'alice')`)
	exec(`insert into issues (key, project_key, number, title, status, created_by, rank)
		select p.key || '-1', p.key, 1, 'Work', 'todo', '{"kind":"user","id":"alice"}', 'm' from projects p where p.key in ('ALPHA', 'BETA')`)
	exec(`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('issue', 'ALPHA-1', 'issue', 'BETA-1', 'mentions')`)
	run("with whole keys", 0, "refs: 1 rows read", "1 of them one of another project than their own", "0 places with wrong keys, 0 tables not read to their end")

	exec(`begin; set local session_replication_role = replica; update refs set target_project_keys = '{}'; commit`)
	run("with a row that lacks a project", 1, "WRONG refs ", "to_id (issue): 1 rows lack the project of what they name there, such as ", "which lacks BETA", "1 places with wrong keys")
}
