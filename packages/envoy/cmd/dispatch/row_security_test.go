package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestRowSecurityCommandTurnsTheSwitchAndSaysWhatStandsInItsWay(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	env := envGetter(map[string]string{"DATABASE_URL": database.Pool.Config().ConnString()})
	exec := func(statement string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	run := func(when string, wantCode int, says []string, args ...string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := runSubcommand(ctx, append([]string{"row-security"}, args...), env, &stdout, &stderr)
		out := stdout.String() + stderr.String()
		if code != wantCode {
			t.Errorf("%s: row-security %s exits %d, want %d:\n%s", when, strings.Join(args, " "), code, wantCode, out)
		}
		for _, part := range says {
			if !strings.Contains(out, part) {
				t.Errorf("%s: row-security %s does not say %q:\n%s", when, strings.Join(args, " "), part, out)
			}
		}
	}

	run("without a word", 2, []string{"row-security on", "row-security off", "row-security status"})
	run("with another word", 2, []string{"row-security status"}, "maybe")

	missing := []string{"the key fill of events has not ended", "the database has no validated checks of the stored keys"}
	run("on a new database", 1, append([]string{"row security stays off"}, missing...), "on")
	run("after the refusal", 0, append([]string{"row security is off", "Dispatch finds open:", "a person has to:"}, missing...), "status")

	exec(`insert into key_fills (table_name, unsourced, done_at) values ('comments', 12, now()), ('asks', 0, now()), ('agent_sessions', null, now())`)
	const closed = "nobody reads these rows once something is hidden, because a row that they name is not there:\n  - 12 rows of comments\n"
	run("with rows whose source is not there", 1, []string{closed + "row-security: row security stays off"}, "on")
	run("with rows whose source is not there", 0, []string{closed, "Dispatch finds open:"}, "status")

	exec(`update row_security_switch set turned_on_at = '2026-12-28T06:00:00Z'`)
	run("half turned on", 0, []string{"row security is on since 2026-12-28T06:00:00Z", "run `envoy-dispatch row-security on` again"}, "status")
	run("half turned on", 0, []string{closed, "row security is on since 2026-12-28T06:00:00Z"}, "on")
	run("once it is finished", 0, []string{"row security has been on for less than 24 hours", "a person has to:", "no name in the database holds the project's key"}, "status")

	exec(`insert into projects (key, name, default_assignee, visibility) values ('WID', 'Widgets', 'olga@example.com', 'private')`)
	run("beside a private project", 1, []string{"row security stays as it is", "the project WID is private"}, "off")
	run("after that refusal", 0, []string{"row security is on since 2026-12-28T06:00:00Z"}, "status")
	exec(`update projects set visibility = 'public'`)
	run("once nothing is private", 0, []string{"row security is off"}, "off")
	run("after it was turned off", 0, []string{"row security is off"}, "status")
}
