package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestZZTheOldCommandLosesEachForm(t *testing.T) {
	for _, row := range []struct{ name, text, word string }{
		{"a clock with an offset of 3 s", "create table late (id integer primary key, at timestamptz);\ninsert into late values (1, clock_timestamp() + interval '3 seconds');\n", "late"},
	} {
		t.Run(row.name, func(t *testing.T) {
			files := crafted{"20261202000001_form.up.sql": row.text, "20261202000002_wait.up.sql": "do $$ begin perform pg_sleep(4); end $$;\n"}
			c := newCutCheckout(t, files)
			code, stdout, stderr := c.run("--database-url", c.server, "--recorded", "production="+c.recorded)
			t.Logf("ZZ %s: exit %d (proven is %d)", row.name, code, exitDone)
			for _, line := range strings.Split(stdout+stderr, "\n") {
				if strings.Contains(line, row.word) {
					t.Logf("ZZ   a line names it: %.300s", line)
				}
			}
			made, _ := filepath.Glob(filepath.Join(c.dir, migrationsPath, "*_baseline.up.sql"))
			slices.Sort(made)
			text, err := os.ReadFile(made[len(made)-1])
			if err != nil {
				t.Fatal(err)
			}
			for _, line := range strings.Split(string(text), "\n") {
				if strings.Contains(line, row.word) || strings.Contains(strings.ToLower(line), "disable trigger") {
					t.Logf("ZZ   baseline: %.260s", line)
				}
			}
		})
	}
}

func TestZZTheOldCommandNamesNoFunctionThatLosesARevoke(t *testing.T) {
	server := testServer(t)
	app := scratchRoles(t, server, "app")[0]
	const role, take = "0002_role.up.sql", "0003_revoke.up.sql"
	set := editedFixtureFile().with(crafted{
		"0001_objects.up.sql": "create table gone (id integer primary key);\ncreate function f(a gone) returns integer language sql as $$ select 1 $$;\ncreate function g() returns integer language sql as $$ select 1 $$;\n",
		role:                  "do $$ begin if to_regrole('" + app + "') is null then create role " + app + " nologin; end if; end $$;\n",
		take:                  "revoke execute on function f(gone), g() from public, " + app + ";\n",
		"0004_gone.up.sql":    "drop table gone cascade;\n",
	})
	repo := newScratchRepo(t)
	commit := repo.commit(set)
	repo.setMain(commit)
	lists := declarations{guards: []guard{{file: role, statements: []string{"do $$"}, role: app}}, dumped: []guard{{file: take, statements: []string{"revoke execute on function f(gone), g()"}}}}
	var log strings.Builder
	text, err := cutBaseline(context.Background(), &log, cutInputs{server: server, repo: repo.dir, from: commit, release: commit, cut: 4, version: cutVersion, lists: lists})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("ZZ the baseline holds the REVOKE: %v; a printed line names g or the REVOKE: %v", strings.Contains(strings.ToLower(text), "revoke execute on function"), strings.Contains(log.String(), "g()") || strings.Contains(strings.ToLower(log.String()), "revoke") || strings.Contains(log.String(), "public.g"))
}
