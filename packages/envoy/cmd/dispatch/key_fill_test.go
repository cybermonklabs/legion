package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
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
