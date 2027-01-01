package main

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/sidebyside"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg"
)

const privateSchema = `
create table projects (key text primary key, visibility text not null default 'public');
create table issues (key text primary key, project_key text not null references projects (key));
create table comments (id int primary key, issue_key text not null references issues (key));
create table holds (id int primary key, project_key text not null);
create table settings (name text primary key);
insert into projects values ('PUB', 'public'), ('PRV', 'private');
insert into issues values ('PUB-1', 'PUB'), ('PRV-1', 'PRV');
insert into comments values (1, 'PUB-1');
insert into holds values (1, 'PRV');`

// A table's rows reach a project through its foreign keys, or through a project_key column that
// names one without a key: the run counts each table's rows in a private project, and names each
// table whose rows reach no project.
func TestTheRunCountsEachTablesRowsInAPrivateProject(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, testpg.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, pool.Close)
	if _, err := pool.Exec(ctx, privateSchema); err != nil {
		t.Fatal(err)
	}
	paths, err := privatePaths(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := paths["settings"]; ok {
		t.Errorf("settings reaches a project by %+v, want no path", paths["settings"])
	}
	want := []privateStep{{Column: "issue_key", Table: "issues", Ref: "key"}, {Column: "project_key", Table: "projects", Ref: "key"}}
	if !slices.Equal(paths["comments"], want) {
		t.Errorf("the path of comments is %+v, want %+v", paths["comments"], want)
	}
	for table, wantRows := range map[string]int{"projects": 1, "issues": 1, "comments": 0, "holds": 1} {
		got, err := privateRows(ctx, pool, table, paths[table])
		if err != nil {
			t.Fatal(err)
		}
		if got != wantRows {
			t.Errorf("%s holds %d rows in a private project, want %d", table, got, wantRows)
		}
	}
	for issue, want := range map[string]bool{"PRV-1": true, "PUB-1": false, "NONE-1": false} {
		got, err := privateRow(ctx, pool, paths["comments"], map[string]any{"id": 2, "issue_key": issue})
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("a comment of %s is in a private project: %v, want %v", issue, got, want)
		}
	}
}

// The report names each table of its scope with no row in a private project on both sides before
// the requests, from the seed or from a Setup, and each whose rows reach no project.
func TestTheReportNamesEachTableWithNoPrivateProjectRow(t *testing.T) {
	t.Parallel()
	run := &runLog{Changed: map[string]bool{}, Private: map[string][2]bool{
		"issues":   {true, true},
		"comments": {true, false},
		"settings": {},
	}, NoPath: map[string]bool{"settings": true}}
	tables := []string{"comments", "issues", "settings"}
	want := []notCovered{
		{What: "comments", Why: "no row in a private project on the head before the requests, from the seed or a Setup, in the world where the base has one"},
		{What: "settings", Why: "its rows reach no project"},
	}
	if got := newReport(nil, tables, run, scope{}).NoPrivateRows; !slices.Equal(got, want) {
		t.Errorf("tables with no private-project row: %+v, want %+v", got, want)
	}
	of := scope{subject: "issues", routes: map[string]bool{}, tables: map[string]bool{"issues": true}}
	if got := newReport([]sidebyside.Mount{}, tables, run, of).NoPrivateRows; len(got) != 0 {
		t.Errorf("tables of the subject issues with no private-project row: %+v, want none", got)
	}
}
