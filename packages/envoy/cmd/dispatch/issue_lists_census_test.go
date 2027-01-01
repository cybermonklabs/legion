package main

import (
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/issuelistseed"
)

func TestTheIssueListsCensusNamesTheRowsEachTableMissesOrMisstates(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const root, child, priority = "CEN-1", "CEN-2", "census-priority"
	execCensusSeed(t, database, "write the project", `insert into projects (key, name, default_assignee) values ('CEN', 'Census', 'alice')`)
	execCensusSeed(t, database, "write an issue and its child", `
		insert into issues (key, project_key, number, title, created_by, rank, parent_key, priority)
		values ($1, 'CEN', 1, 'Root', '{"kind":"user","id":"alice"}', 'a', null, 1), ($2, 'CEN', 2, 'Child', '{"kind":"user","id":"alice"}', 'b', $1, null)`, root, child)
	writeCensusPriority(t, database, priority, root)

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
		if err := storetest.WithoutStatementTimeout(t.Context(), database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
				return err
			}
			written, err := tx.Exec(t.Context(), fault.statement, child)
			if err == nil && written.RowsAffected() != 1 {
				err = fmt.Errorf("%d rows written, want 1", written.RowsAffected())
			}
			return err
		}); err != nil {
			t.Fatalf("%s: %v", fault.name, err)
		}
		require(fault.name, 1, fault.resolved, fault.members, fault.fields)
		for _, repair := range []string{
			`delete from issue_resolved r where not exists (select from issues i where i.key = r.issue_key)`,
			`delete from priority_members m where not exists (select from issues i where i.key = m.issue_key)`,
			`select issue_resolved_recompute(array(select key from issues), false)`,
			`select priority_members_recompute(array(select key from issues), null, false)`,
		} {
			execCensusSeed(t, database, "repair both tables", repair)
		}
		require(fault.name+", then written again", 0, clean, clean, noneGone)
	}
}

func execCensusSeed(t *testing.T, database *store.Store, what, statement string, arguments ...any) {
	t.Helper()
	if err := storetest.WithoutStatementTimeout(t.Context(), database.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), statement, arguments...)
		return err
	}); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func writeCensusPriority(t *testing.T, database *store.Store, id, advancedBy string) {
	t.Helper()
	execCensusSeed(t, database, "write the priority "+id, `
		insert into priority_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ('priority', $1, 'priority', 'project', 'live', jsonb_build_object('title', $1::text, 'owner', 'person-0', 'rank', $1::text, 'description', ''),
		        $2, '{"kind":"user","id":"person-0"}'::jsonb, 0)`, id, issuelistseed.Epoch)
	execCensusSeed(t, database, "write the state of "+id+" and the issue that advances it", `
		insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select from_kind, from_id, kind, to_kind, to_id, $2::timestamptz, '{"kind":"user","id":"person-0"}'::jsonb, 0
		from (
			select 'priority' as from_kind, $1::text as from_id, 'state' as kind, 'value' as to_kind, 'live' as to_id
			union all
			select 'issue', $3::text, 'advances', 'priority', $1
		) stated`, id, issuelistseed.Epoch, advancedBy)
}
