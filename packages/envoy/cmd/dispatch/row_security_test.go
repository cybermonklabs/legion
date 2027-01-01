package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestRowSecurityCommandTurnsTheSwitchAndSaysWhatStandsInItsWay(t *testing.T) {
	stampBuild(t, "counted0commit")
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

	run("on a database that no server uses", 1, []string{"row security stays as it is: server_processes names no server"}, "on")
	registerServer(t, database, countedServer, buildCommit, true)
	missing := []string{"the database has no validated checks of the stored keys"}
	run("on a new database", 1, append([]string{"row security stays off"}, missing...), "on")
	run("after the refusal", 0, append([]string{"row security is off", "Dispatch finds open:", "before row security is turned on:", "one complete pass of the check that reads every table with rules as a request", "the times of one busy hour stood beside those of the same hour before", "every pod of Dispatch that ran when row security went on has ended", "before the first private project and the first limited person"}, missing...), "status")

	exec(`update row_security_switch set turned_on_at = '2026-12-28T06:00:00Z'`)
	run("half turned on", 0, []string{"row security is on since 2026-12-28T06:00:00Z", "run `envoy-dispatch row-security on` again"}, "status")
	registerServer(t, database, olderServer, "another0commit", true)
	run("beside a server of another build", 1, []string{"row security stays as it is: the server " + olderServer + " runs commit another0commit"}, "on")
	run("after that refusal", 0, []string{"run `envoy-dispatch row-security on` again"}, "status")
	exec(`update row_security_switch set turned_on_at = null`)
	run("off, beside a server of another build", 1, []string{"row security stays as it is: the server " + olderServer + " runs commit another0commit"}, "on")
	run("after the refusal that names the server", 0, []string{"row security is off"}, "status")
	exec(`delete from server_processes where commit = 'another0commit'`)
	exec(`update row_security_switch set turned_on_at = '2026-12-28T06:00:00Z'`)
	run("half turned on", 0, []string{"row security is on since 2026-12-28T06:00:00Z"}, "on")
	run("once it is finished", 0, append([]string{"row security is on since 2026-12-28T06:00:00Z", "each release that protects rows is in production", "no name in the database holds the project's key"}, missing...), "status")

	exec(`insert into people (email, member_kind) values ('dave@example.com', 'restricted')`)
	run("beside a limited person", 1, []string{"row security stays as it is", "the person dave@example.com is limited"}, "off")
	run("after that refusal", 0, []string{"row security is on since 2026-12-28T06:00:00Z"}, "status")
	exec(`update people set member_kind = 'full'; insert into projects (key, name, default_assignee, visibility) values ('WID', 'Widgets', 'olga@example.com', 'private')`)
	run("beside a private project", 0, []string{"row security is off"}, "off")
	run("after it was turned off", 0, []string{"row security is off"}, "status")
}
