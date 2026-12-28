package main

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestTheIssueListsCensusNamesTheRowsEachTableMissesOrMisstates(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const root, child, priority = "CEN-1", "CEN-2", "census-priority"
	execV1(t, database, "write the project", `insert into projects (key, name, default_assignee) values ('CEN', 'Census', 'alice')`)
	execV1(t, database, "write an issue and its child", `
		insert into issues (key, project_key, number, title, created_by, rank, parent_key, priority)
		values ($1, 'CEN', 1, 'Root', '{"kind":"user","id":"alice"}', 'a', null, 1), ($2, 'CEN', 2, 'Child', '{"kind":"user","id":"alice"}', 'b', $1, null)`, root, child)
	writeV1Priority(t, database, priority, root)

	const clean, noneGone = "missing=0 differing=0 unexpected=0", "fields_differing=0 issue_gone=0"
	require := func(stage string, code int, resolved, members, fields string) {
		t.Helper()
		var out, errOut strings.Builder
		got := census(t.Context(), []string{"--issue-lists"}, database.Pool.Config().ConnString(), &out, &errOut)
		for _, want := range []string{"census: issue_resolved " + resolved + "\n", "census: priority_members " + members + "\n", "census: priority_members " + fields + "\n"} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("%s: the census prints no line %q:\n%s", stage, want, out.String())
			}
		}
		if got != code || errOut.Len() > 0 {
			t.Errorf("%s: the census exits %d, want %d:\n%s%s", stage, got, code, out.String(), errOut.String())
		}
	}
	require("as the triggers wrote both tables", 0, clean, clean, noneGone)
	for _, fault := range []struct{ name, statement, resolved, members, fields string }{
		{"a row of issue_resolved deleted", `delete from issue_resolved where issue_key = $1`, "missing=1 differing=0 unexpected=0", clean, noneGone},
		{"a row of issue_resolved made wrong", `update issue_resolved set priority = 3 where issue_key = $1`, "missing=0 differing=1 unexpected=0", clean, noneGone},
		{"a row of issue_resolved left without its issue", `insert into issue_resolved select (jsonb_populate_record(r, jsonb_build_object('issue_key', 'CEN-9'))).* from issue_resolved r where r.issue_key = $1`,
			"missing=0 differing=0 unexpected=1", clean, noneGone},
		{"a row of priority_members deleted", `delete from priority_members where issue_key = $1`, clean, "missing=1 differing=0 unexpected=0", noneGone},
		{"a row of priority_members made wrong", `update priority_members set own = true where issue_key = $1`, clean, "missing=0 differing=1 unexpected=0", noneGone},
		{"a field of priority_members made wrong", `update priority_members set rank = 'z' where issue_key = $1`, clean, clean, "fields_differing=1 issue_gone=0"},
		{"a row of priority_members left without its issue", `insert into priority_members select (jsonb_populate_record(m, jsonb_build_object('issue_key', 'CEN-9'))).* from priority_members m where m.issue_key = $1`,
			clean, "missing=0 differing=0 unexpected=1", "fields_differing=0 issue_gone=1"},
	} {
		seedV1(t, database, fault.name, func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
				return err
			}
			written, err := tx.Exec(ctx, fault.statement, child)
			if err == nil && written.RowsAffected() != 1 {
				err = fmt.Errorf("%d rows written, want 1", written.RowsAffected())
			}
			return err
		})
		require(fault.name, 1, fault.resolved, fault.members, fault.fields)
		for _, repair := range []string{
			`delete from issue_resolved r where not exists (select from issues i where i.key = r.issue_key)`,
			`delete from priority_members m where not exists (select from issues i where i.key = m.issue_key)`,
			`select issue_resolved_recompute(array(select key from issues), false)`,
			`select priority_members_recompute(array(select key from issues), null, false)`,
		} {
			execV1(t, database, "repair both tables", repair)
		}
		require(fault.name+", then written again", 0, clean, clean, noneGone)
	}
}

func TestTheCensusPrintsNoPartOfTheDatabasePassword(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct{ dsn, want string }{
		"a space after password=": {"host=127.0.0.1 port=1 user=dispatch dbname=dispatch password= zqtail0123 sslmode=requir",
			"connect to Postgres: DATABASE_URL cannot be parsed as a Postgres DSN"},
		"an @ in the password": {"postgres://dispatch:madeuphead" + "@" + "zqtail0123" + "@" + "127.0.0.1:1/dispatch",
			`DATABASE_URL cannot be read: it holds an "@" after its user name and password`},
		"a password that is not valid UTF-8": {"postgres://dispatch:madeuphead%FFzqtail0123" + "@" + "127.0.0.1:1/dispatch?sslmode=disable",
			"connect to Postgres at 127.0.0.1:1: the driver's error is not printed: the password of this connection is not valid UTF-8"},
	} {
		for _, form := range []string{"--issue-lists", "--store"} {
			t.Run(form+" "+name, func(t *testing.T) {
				var out, errOut strings.Builder
				code := census(t.Context(), []string{form}, row.dsn, &out, &errOut)
				if code != 2 || !strings.HasPrefix(errOut.String(), "census: "+row.want) {
					t.Errorf("the census exits %d saying %q, want 2 and %q", code, errOut.String(), row.want)
				}
				for _, part := range []string{"madeuphead", "zqtail"} {
					if printed := out.String() + errOut.String(); strings.Contains(printed, part) {
						t.Errorf("the census prints %q of the password: %s", part, printed)
					}
				}
			})
		}
	}
}
