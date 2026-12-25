package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

const selectorSchema = `create table alpha (id bigint primary key);
create table beta (id bigint primary key);
create view beta_view as select id from beta;
create table gamma (id bigint primary key);
create function gamma_count() returns bigint language sql stable as $$ select count(*) from gamma $$;
create table delta (id bigint primary key);
create table epsilon (delta_id bigint);
create function delta_audit() returns trigger language plpgsql as $$ begin insert into epsilon (delta_id) values (new.id); return new; end $$;
create trigger delta_audit after insert on delta for each row execute function delta_audit();
create function dyn_exec() returns void language plpgsql as $$ begin execute 'delete from ' || 'alpha'; end $$;
create table default_target (id bigint);
create function default_fill() returns bigint language plpgsql as $$ begin insert into default_target (id) values (1); return 1; end $$;
create table default_source (id bigint default default_fill());
create table "with.dot" (id bigint primary key);
create table "quo""te" (id bigint primary key);
create table a$b (id bigint primary key);
create table a (id bigint);
create table owner_of (id bigserial);
`

// The selector keeps each existing table that a migration's statements touch, through a view, a
// called function, a trigger, a column's default or an owned sequence, and each that its run was
// seen to lock. SQL that it cannot resolve touches every table. A table that the migration makes is
// never kept.
func TestTheSelectorKeepsEveryExistingTableTheMigrationTouches(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	conn, err := pgx.Connect(ctx, testdb.DatabaseOn(t, serverURL(t), "", "dml_selector"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(ctx) })
	if _, err := conn.Exec(ctx, selectorSchema); err != nil {
		t.Fatal(err)
	}
	cat, err := readCatalog(ctx, conn)
	if err != nil {
		t.Fatal(err)
	}
	var every []string
	for name, relation := range cat.byName {
		if relation.Kind == "r" {
			every = append(every, name)
		}
	}
	slices.Sort(every)
	for _, row := range []struct {
		name          string
		sql           string
		observed      []string
		kept, created []string
	}{
		{name: "statement", sql: "alter table alpha add column c text", kept: []string{"alpha"}},
		{name: "view", sql: "insert into alpha (id) select id from beta_view", kept: []string{"alpha", "beta", "beta_view"}},
		{name: "function", sql: "select gamma_count()", kept: []string{"gamma"}},
		{name: "trigger", sql: "insert into delta (id) values (1)", kept: []string{"delta", "epsilon"}},
		{name: "column_default_function", sql: "insert into default_source default values", kept: []string{"default_source", "default_target"}},
		{name: "owned_sequence", sql: "select nextval('owner_of_id_seq')", kept: []string{"owner_of"}},
		{name: "quoted_names", sql: "alter table \"with.dot\" add column c text;\nalter table \"quo\"\"te\" add column c text;", kept: []string{`"quo""te"`, `"with.dot"`}},
		{name: "dollar_name", sql: "alter table a$b add column c text", kept: []string{`"a$b"`}},
		{name: "unresolved", sql: "select dyn_exec()", kept: every},
		{name: "observed_lock", sql: "alter table alpha add column c text", observed: []string{"beta"}, kept: []string{"alpha", "beta"}},
		{name: "created_relation", sql: "create table fresh (id bigint);\nalter table fresh add column c text;\ninsert into fresh (id) select id from alpha;", kept: []string{"alpha"}, created: []string{"fresh"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			statements, err := pgmigrate.StatementLocks(ctx, conn, row.sql, pgmigrate.LockTimeout)
			if err != nil {
				t.Fatal(err)
			}
			observed := map[string]bool{}
			for _, name := range row.observed {
				observed[name] = true
			}
			selected := selectRelations(statements, observed, cat)
			var kept []string
			for _, relation := range selected.Kept {
				kept = append(kept, relation.Name)
			}
			if row.name == "unresolved" {
				kept = slices.DeleteFunc(kept, func(name string) bool { return cat.byName[name].Kind != "r" })
			}
			if !slices.Equal(kept, row.kept) || !slices.Equal(selected.Created, row.created) {
				t.Errorf("kept %v and created %v, want %v and %v\n%s", kept, selected.Created, row.kept, row.created, strings.Join(selected.Lines, "\n"))
			}
			for _, name := range slices.Concat(kept, selected.Created) {
				if !slices.ContainsFunc(selected.Lines, func(line string) bool {
					return strings.HasPrefix(line, "sessions on "+name+":") || strings.HasPrefix(line, "no sessions on "+name+":")
				}) {
					t.Errorf("the selector's log does not name %s:\n%s", name, strings.Join(selected.Lines, "\n"))
				}
			}
		})
	}
}
