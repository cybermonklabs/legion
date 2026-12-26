package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func TestRecreatedTablesKeepTheirOriginalPolicyEvidence(t *testing.T) {
	t.Parallel()
	c, target := runtimeTarget(t, "recreated_policy", "select 1;", "create table original_a(id int); create table original_b(id int);")
	ctx := judgingContext(t)
	conn, err := c.server.connect(ctx, target.Template)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.WithoutCancel(ctx))
	for _, row := range []struct {
		name, sql string
		kept      []string
		rows      []string
		fails     bool
	}{
		{"recreated", "update original_a set id=1; update original_b set id=1; drop table original_a; create table original_a(id int);", []string{"original_a", "original_b"}, []string{"original_a", "original_b"}, true},
		{"drop_only", "drop table original_a; create table original_a(id int);", []string{"original_a"}, nil, true},
		{"new", "create table fresh_a(id int); create table fresh_b(id int); insert into fresh_a values(1); insert into fresh_b values(1);", nil, nil, false},
		{"replacement_rows", "drop table original_a; create table original_a(id int); insert into original_a values(1); update original_b set id=1;", []string{"original_a", "original_b"}, []string{"original_b"}, true},
		{"renamed", "alter table original_a rename to renamed_a; update renamed_a set id=1; update original_b set id=1;", []string{"original_a", "original_b"}, []string{"original_a", "original_b"}, true},
		{"rollback", "savepoint before_replacement; drop table original_a; create table original_a(id int); rollback to before_replacement; update original_a set id=1; update original_b set id=1;", []string{"original_a", "original_b"}, []string{"original_a", "original_b"}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			statements, err := pgmigrate.StatementLocks(ctx, conn, row.sql, pgmigrate.LockTimeout)
			if err != nil {
				t.Fatal(err)
			}
			selected := selectRelations(statements, nil, target.Catalog)
			var kept []string
			for _, relation := range selected.Kept {
				kept = append(kept, relation.Name)
			}
			if !slices.Equal(kept, row.kept) {
				t.Fatalf("kept %v, want %v", kept, row.kept)
			}
			j := judgement{Catalog: target.Catalog, Statements: statements, Kept: selected.names()}
			if got := j.staticRowTables(); !slices.Equal(got, row.rows) {
				t.Errorf("physical row tables %v, want %v", got, row.rows)
			}
			j.List = everyPageList{"original_a": {Relation: "original_a", Source: "shell"}}
			if j.everyPageList().passed() == row.fails {
				t.Error("every-page-list did not distinguish the original table from a genuinely new one")
			}
			if j.writeBound().passed() == row.fails {
				t.Errorf("write-bound passed=%t, want %t", j.writeBound().passed(), !row.fails)
			}
			if len(row.rows) > 1 && j.oneTable().passed() {
				t.Error("writes before replacement escaped one-table")
			}
			if row.fails {
				j.Transactions = []observedTransaction{{Locks: []observedLock{grantedLock("original_a", "AccessExclusiveLock", time.Second)}}}
				if j.holdTimer().passed() {
					t.Error("the original table's long hold escaped hold-timer")
				}
				j.Transactions[0].Locks = append(j.Transactions[0].Locks, grantedLock("original_b", "ShareLock", time.Millisecond))
				j.Kept["original_b"] = true
				if j.oneTable().passed() {
					t.Error("the original table's strong lock escaped one-table")
				}
				j.Probes = []probeResult{{Relation: "original_a", Kind: holdRead, Took: 6 * time.Second}}
				if j.readProbe().passed() {
					t.Error("the original table's reader wait escaped read-probe")
				}
				selected = selectRelations([]pgmigrate.StatementLock{{CreatedRelations: []string{"original_a"}}}, map[string]bool{"original_a": true}, target.Catalog)
				if !selected.names()["original_a"] {
					t.Error("a pre-migration observed OID was suppressed by a replacement name")
				}
			}
		})
	}
}

func TestRelationOnlyLocksDoNotBecomePhysicalRowEffects(t *testing.T) {
	t.Parallel()
	c, target := runtimeTarget(t, "relation_only", "select 1;", "create table lock_a(id int); create table lock_b(id int);")
	ctx := judgingContext(t)
	conn, err := c.server.connect(ctx, target.Template)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.WithoutCancel(ctx))
	for _, row := range []struct {
		name, sql, mode string
		passes          bool
	}{
		{"relation_locks", "lock table lock_a, lock_b in row share mode", "RowShareLock", true},
		{"row_locks", "select * from lock_a for share; select * from lock_b for share", "RowShareLock", false},
		{"writes", "update lock_a set id=1; update lock_b set id=1", "RowExclusiveLock", false},
		{"mixed_same_mode", "lock table lock_a, lock_b in row share mode; select * from lock_b for share", "RowShareLock", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			statements, err := pgmigrate.StatementLocks(ctx, conn, row.sql, pgmigrate.LockTimeout)
			if err != nil {
				t.Fatal(err)
			}
			j := judgement{Catalog: target.Catalog, Statements: statements, Kept: selectRelations(statements, nil, target.Catalog).names(),
				Transactions: []observedTransaction{{Locks: []observedLock{grantedLock("lock_a", row.mode, time.Millisecond), grantedLock("lock_b", row.mode, time.Millisecond)}}}}
			if got := j.oneTable(); got.passed() != row.passes {
				t.Fatalf("one-table=%+v, want passed=%t", got, row.passes)
			}
			if row.passes {
				j.Statements = nil
				if j.oneTable().passed() {
					t.Error("unexplained observed row locks passed")
				}
				j.Statements = append(statements, pgmigrate.StatementLock{Reasons: []string{"unresolved function"}})
				if j.oneTable().passed() {
					t.Error("unresolved fallback lost conservative row-lock evidence")
				}
			}
		})
	}
}

func TestListedCatalogLocksUseTheirQualifiedIdentityOnly(t *testing.T) {
	t.Parallel()
	c, target := runtimeTarget(t, "catalog_policy", "select 1;", "create table public.pg_database(id int);")
	ctx := judgingContext(t)
	conn, err := c.server.connect(ctx, target.Template)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.WithoutCancel(ctx))
	list, err := readEveryPageList(everyPageTablesJSON)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, sql, request string
		blocked            bool
	}{
		{"catalog", "lock table pg_catalog.pg_database in access exclusive mode", "pg_catalog.pg_database", true},
		{"public", "lock table public.pg_database in access exclusive mode", "pg_database", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			statements, err := pgmigrate.StatementLocks(ctx, conn, row.sql, writeBound)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.ContainsFunc(statements, func(s pgmigrate.StatementLock) bool {
				return slices.ContainsFunc(s.Requests, func(r pgmigrate.RelationLockRequest) bool {
					return r.Relation == row.request && r.Mode == "AccessExclusiveLock"
				})
			}) {
				t.Fatalf("typed reader lost %s: %+v", row.request, statements)
			}
			selected := selectRelations(statements, nil, target.Catalog)
			j := judgement{Catalog: target.Catalog, List: list, Statements: statements, Kept: selected.names()}
			if j.everyPageList().passed() == row.blocked {
				t.Errorf("every-page-list=%+v, want blocked=%t", j.everyPageList(), row.blocked)
			}
			if row.blocked && len(selected.Kept) != 0 {
				t.Errorf("catalog relations entered holder selection: %+v", selected)
			}
			if !j.oneTable().passed() {
				t.Error("catalog relation counted toward one-table")
			}
		})
	}
	if _, ok := target.Catalog.pageEntry("pg_database", list); ok {
		t.Error("an unqualified name matched the pg_catalog entry instead of public")
	}
	if _, listed := target.Catalog.pageEntry(`"pg_catalog"."pg_database"`, list); !listed {
		t.Error("quoted catalog identity did not match the listed catalog relation")
	}
}

func isolatedSettingsChecker(t *testing.T, out *bytes.Buffer) *checker {
	t.Helper()
	c := testChecker(t, out)
	ctx := judgingContext(t)
	role := c.server.nextName("defaults_role")
	var secret [16]byte
	if _, err := rand.Read(secret[:]); err != nil {
		t.Fatal(err)
	}
	password := hex.EncodeToString(secret[:])
	identifier := pgx.Identifier{role}.Sanitize()
	if _, err := c.server.admin.Exec(ctx, "create role "+identifier+" login superuser password '"+password+"'"); err != nil {
		t.Fatal(err)
	}
	login := *c.server.url
	login.User = url.UserPassword(role, password)
	c.server.url = &login
	return c
}

func TestPrefixRoleDefaultsDoNotLeakBackward(t *testing.T) {
	var out bytes.Buffer
	c := isolatedSettingsChecker(t, &out)
	ctx := judgingContext(t)
	ch := fixtureChange(t, files(
		"11_triggered.up.sql", "update things set kind='filled';",
		"12_role.up.sql", "alter role current_user set session_replication_role=replica;",
		"13_reset.up.sql", "alter role current_user reset all;",
		"14_last.up.sql", "select 1;",
	))
	base, err := c.buildBase(ctx, ch.Base, ch.BaseMigrations)
	if err != nil {
		t.Fatal(err)
	}
	execOn(t, c, base, "create table role_sink(id int); create function role_effect() returns trigger language plpgsql as $$ begin insert into role_sink values(1); return new; end $$; create trigger role_effect after update on things for each row execute function role_effect(); insert into things(kind) values('original');")
	targets, first, err := c.startingSchemas(ctx, base, ch, 3)
	if err != nil || first != "" || len(targets) != 4 {
		t.Fatalf("prefix setup: targets=%d first=%q error=%v\n%s", len(targets), first, err, out.String())
	}
	for i, want := range []string{"origin", "origin", "replica", "origin"} {
		t.Run(targets[i].Migration.Name, func(t *testing.T) {
			prefix := prefixChecker(t, c, targets[i])
			for _, template := range []bool{true, false} {
				database := targets[i].Template
				if !template {
					database = prefix.server.nextName("settings_copy")
					if err := prefix.server.create(ctx, database, targets[i].Template); err != nil {
						t.Fatal(err)
					}
				}
				conn, err := prefix.server.connect(ctx, database)
				if err != nil {
					t.Fatal(err)
				}
				var got string
				err = conn.QueryRow(ctx, "select pg_catalog.current_setting('session_replication_role')").Scan(&got)
				conn.Close(context.WithoutCancel(ctx))
				if err != nil || got != want {
					t.Errorf("prefix %d template=%t role default=%q, want %q: %v", i, template, got, want, err)
				}
			}
		})
	}
	if targets[0].Unreadable != nil {
		t.Fatal(targets[0].Unreadable)
	}
	if len(targets[0].Statements) != 1 {
		t.Fatalf("the earlier migration has %d statements, want 1", len(targets[0].Statements))
	}
	selected := selectRelations(targets[0].Statements, nil, targets[0].Catalog)
	j := judgement{Catalog: targets[0].Catalog, Statements: targets[0].Statements, Kept: selected.names()}
	if j.oneTable().passed() || !slices.Equal(targets[0].Statements[0].RowEffects.Writes, []string{"role_sink", "things"}) {
		t.Fatalf("later role default hid the earlier trigger: %+v", j.Statements)
	}
	earlier := prefixChecker(t, c, targets[0])
	database := earlier.server.nextName("earlier_child")
	if err := earlier.server.create(ctx, database, targets[0].Template); err != nil {
		t.Fatal(err)
	}
	run, err := earlier.applyOnce(ctx, database, targets[0].Set, "earlier child after later role defaults")
	if err != nil || run.Exit != 0 {
		t.Fatalf("earlier child: %v %+v", err, run)
	}
	conn, err := earlier.server.connect(ctx, database)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.WithoutCancel(ctx))
	var writes int
	if err := conn.QueryRow(ctx, "select pg_catalog.count(*) from role_sink").Scan(&writes); err != nil || writes != 1 {
		t.Fatalf("earlier child's trigger wrote %d rows, want 1: %v", writes, err)
	}
}

func TestFileCopiesPreserveDatabaseAndRoleDefaults(t *testing.T) {
	var out bytes.Buffer
	c := isolatedSettingsChecker(t, &out)
	ctx := judgingContext(t)
	ch := fixtureChange(t)
	base, err := c.buildBase(ctx, ch.Base, ch.BaseMigrations)
	if err != nil {
		t.Fatal(err)
	}
	execOn(t, c, base, "do $$ begin execute pg_catalog.format('alter database %I set work_mem = %L', current_database(), '7MB'); execute pg_catalog.format('alter role %I in database %I set statement_timeout = %L', current_user, current_database(), '30s'); execute pg_catalog.format('alter role %I in database %I set search_path = public, pg_catalog', current_user, current_database()); end $$;")
	for range 2 {
		copy := c.server.nextName("defaults_copy")
		if err := c.server.create(ctx, copy, base); err != nil {
			t.Fatal(err)
		}
		conn, err := c.server.connect(ctx, copy)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec(ctx, "set statement_timeout='1s'; reset statement_timeout"); err != nil {
			t.Fatal(err)
		}
		var timeout, memory, path string
		err = conn.QueryRow(ctx, "select pg_catalog.current_setting('statement_timeout'), pg_catalog.current_setting('work_mem'), pg_catalog.current_setting('search_path')").Scan(&timeout, &memory, &path)
		conn.Close(context.WithoutCancel(ctx))
		if err != nil || timeout != "30s" || memory != "7MB" || path != "public, pg_catalog" {
			t.Fatalf("FILE_COPY defaults: timeout=%q work_mem=%q search_path=%q error=%v", timeout, memory, path, err)
		}
		base = copy
	}
}

func TestDatabaseSettingListsPreserveQuotedElements(t *testing.T) {
	for _, row := range []struct {
		value string
		want  []string
	}{
		{"public, pg_catalog", []string{"public", "pg_catalog"}},
		{`"$user", "with,comma", "quo""te"`, []string{"$user", "with,comma", `quo"te`}},
		{"", nil},
	} {
		got, err := settingList(row.value)
		if err != nil || !slices.Equal(got, row.want) {
			t.Errorf("settingList(%q)=%q, %v; want %q", row.value, got, err, row.want)
		}
	}
	for _, wrong := range []string{`"unfinished`, "public,", "public; select 1"} {
		if _, err := settingList(wrong); err == nil {
			t.Errorf("malformed setting list %q accepted", wrong)
		}
	}
}

func TestReplacementBoundsDoNotExplainOriginalReaderWaits(t *testing.T) {
	original := statementOf("drop table ordinary", "ordinary", "AccessExclusiveLock", 100*time.Millisecond)
	replacement := statementOf("create table ordinary(id int)", "ordinary", "AccessExclusiveLock", 5*time.Second)
	replacement.CreatedRelations = []string{"ordinary"}
	replacement.Requests[0].Created = true
	j := judgement{
		Statements: []pgmigrate.StatementLock{original, replacement},
		Kept:       map[string]bool{"ordinary": true},
		Probes:     []probeResult{{Relation: "ordinary", Kind: holdRead, Took: 700 * time.Millisecond}},
	}
	if j.readProbe().passed() {
		t.Error("the replacement's larger bound excused a wait behind the original table")
	}
	j.Probes[0].Took = 500 * time.Millisecond
	if !j.readProbe().passed() {
		t.Error("a reader within the original request's margin failed")
	}
}

func TestTrustedConnectRepinsSearchPathAfterLoginTrigger(t *testing.T) {
	t.Parallel()
	c, target := runtimeTarget(t, "login_observer_path", "select 1;", `
		create schema login_mask;
		create function public.mask_login() returns event_trigger language plpgsql as $$
		begin perform pg_catalog.set_config('search_path', 'login_mask, public', false); end $$;
		create event trigger mask_login on login execute function public.mask_login();
	`)
	ctx := judgingContext(t)
	raw, err := c.server.connect(ctx, target.Template)
	if err != nil {
		t.Fatal(err)
	}
	var rawPath string
	err = raw.QueryRow(ctx, "select pg_catalog.current_setting('search_path')").Scan(&rawPath)
	raw.Close(context.WithoutCancel(ctx))
	if err != nil || rawPath != "login_mask, public" {
		t.Fatalf("login trigger did not establish the untrusted path: %q %v", rawPath, err)
	}
	observer, err := c.server.trustedConnect(ctx, target.Template)
	if err != nil {
		t.Fatal(err)
	}
	defer observer.Close(context.WithoutCancel(ctx))
	var trustedPath string
	if err := observer.QueryRow(ctx, "select pg_catalog.current_setting('search_path')").Scan(&trustedPath); err != nil || trustedPath != "pg_catalog, pg_temp" {
		t.Fatalf("observer retained the login trigger's path: %q %v", trustedPath, err)
	}
}

func TestOnlyPremigrationOIDsSupplyObservedPolicyEvidence(t *testing.T) {
	original := relationInfo{OID: 17001, Name: "ordinary", Schema: "public", Relname: "ordinary", Kind: "r"}
	cat := catalog{byOID: map[uint32]relationInfo{original.OID: original}, byName: map[string]relationInfo{original.Name: original}}
	transactions := nameTransactions("replaced table", []reducedTransaction{{Locks: []reducedLock{
		{Relation: original.OID, LockType: "relation", Mode: "AccessExclusiveLock", Granted: true, Hold: time.Second},
		{Relation: 17002, LockType: "relation", Mode: "AccessExclusiveLock", Granted: true, Hold: time.Second},
	}}}, cat, nil, nil, 0)
	if len(transactions) != 1 || len(transactions[0].Locks) != 1 || transactions[0].Locks[0].Relation != "ordinary" {
		t.Fatalf("original and replacement OIDs were conflated: %+v", transactions)
	}
	statements := []pgmigrate.StatementLock{{CreatedRelations: []string{"ordinary"}}}
	selected := selectRelations(statements, observedRelations(runResult{Transactions: transactions}, cat), cat)
	j := judgement{Catalog: cat, Statements: statements, Kept: selected.names(), Transactions: transactions}
	if !selected.names()["ordinary"] || j.holdTimer().passed() || j.writeBound().passed() {
		t.Fatalf("the original OID's unexplained strong lock was exempted: selection=%+v hold=%+v bound=%+v", selected, j.holdTimer(), j.writeBound())
	}
}
