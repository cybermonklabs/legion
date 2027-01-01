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

	missing := []string{"the database has no validated checks of the stored keys"}
	run("on a new database", 1, append([]string{"row security stays off"}, missing...), "on")
	run("after the refusal", 0, append([]string{"row security is off", "Dispatch finds open:", "before row security is turned on:", "met its time limits for 24 hours", "before the first private project and the first limited person"}, missing...), "status")

	exec(`update row_security_switch set turned_on_at = '2026-12-28T06:00:00Z'`)
	run("half turned on", 0, []string{"row security is on since 2026-12-28T06:00:00Z", "run `envoy-dispatch row-security on` again"}, "status")
	run("half turned on", 0, []string{"row security is on since 2026-12-28T06:00:00Z"}, "on")
	run("once it is finished", 0, []string{"row security has been on for less than 24 hours", "each release that protects rows is in production", "no name in the database holds the project's key"}, "status")

	exec(`insert into people (email, member_kind) values ('dave@example.com', 'restricted')`)
	run("beside a limited person", 1, []string{"row security stays as it is", "the person dave@example.com is limited"}, "off")
	run("after that refusal", 0, []string{"row security is on since 2026-12-28T06:00:00Z"}, "status")
	exec(`update people set member_kind = 'full'; insert into projects (key, name, default_assignee, visibility) values ('WID', 'Widgets', 'olga@example.com', 'private')`)
	run("beside a private project", 0, []string{"row security is off"}, "off")
	run("after it was turned off", 0, []string{"row security is off"}, "status")

	exec(`insert into key_fills (table_name, started_at, done_at) values ('agent_sessions_keys', now(), now());
		update key_fill_control set watched_until = now() - interval '1 second'`)
	const start = "update key_fill_control set watched_until = "
	run("once the watch of the key fill has ended", 0, []string{"row security is off", start}, "off")
	run("while the readers are to be worked out", 0, []string{"row security is off", start}, "status")
	run("while the readers are to be worked out", 1, []string{"row security stays off", start}, "on")
}
