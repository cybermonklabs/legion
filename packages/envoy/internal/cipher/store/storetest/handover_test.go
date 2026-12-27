package storetest

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

func connect(t *testing.T, databaseURL string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(testwait.Context(t), databaseURL)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func exec(t *testing.T, conn *pgx.Conn, statements ...string) {
	t.Helper()
	for _, statement := range statements {
		if _, err := conn.Exec(testwait.Context(t), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

func oid(t *testing.T, conn *pgx.Conn) (oid uint32) {
	t.Helper()
	if err := conn.QueryRow(testwait.Context(t), "select oid from pg_database where datname = current_database()").Scan(&oid); err != nil {
		t.Fatal(err)
	}
	return oid
}

func contents(t *testing.T, conn *pgx.Conn) string {
	t.Helper()
	ctx := testwait.Context(t)
	read := func(statement string) []string {
		rows, err := conn.Query(ctx, statement)
		if err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
		return lines
	}
	var all []string
	for _, table := range read("select format('%I.%I', schemaname, tablename) from pg_tables where schemaname not in ('pg_catalog', 'information_schema') order by 1") {
		all = append(all, table, fmt.Sprintf("%q", read("select t::text from "+table+" t")))
	}
	for _, statement := range []string{
		"select format('%s %s %s %s', table_name, column_name, data_type, column_default) from information_schema.columns where table_schema = 'broker_test' order by 1",
		"select indexdef from pg_indexes where schemaname = 'broker_test' order by 1",
		"select conrelid::regclass::text || ' ' || conname || ' ' || pg_get_constraintdef(oid) from pg_constraint where conrelid <> 0 order by 1",
		"select tgenabled::text || pg_get_triggerdef(oid) from pg_trigger where not tgisinternal order by 1",
		"select pg_get_functiondef(oid) from pg_proc where oid >= 16384 and prokind = 'f' order by 1",
		"select sequencename || ' ' || coalesce(last_value::text, 'unused') from pg_sequences order by 1",
		"select relname || ' ' || relfilenode || ' ' || relpages || ' ' || reltuples || ' ' || coalesce(relacl::text, '') from pg_class where oid >= 16384 order by 1",
		"select rolname from pg_roles order by 1",
		"select unnest(setconfig) from pg_db_role_setting s join pg_database d on d.oid = setdatabase where datname = current_database() order by 1",
		"select n_live_tup || ' ' || n_dead_tup || ' ' || seq_scan from pg_stat_user_tables where n_live_tup + n_dead_tup > 0",
	} {
		all = append(all, read(statement)...)
	}
	return strings.Join(all, "\n")
}

func TestADatabaseIsHandedOnOnlyAsTheTemplate(t *testing.T) {
	const insertAudit = "insert into audit (kind, actor) values ('plant', 'handover')"
	const insertRevision = `insert into policy_revisions (snapshot_digest, profile_generation, profile_file_digest, configuration_digest, descriptor_version, snapshot)
		values ('plant', 1, 'plant', 'plant', 1, '{}')`
	raw := rawServerURL(t)
	template := template(t, raw)
	fresh := adminPool(t).DatabaseOn(t, template, "broker_test", "search_path="+testSchema)
	want := contents(t, connect(t, fresh))

	for _, plant := range []struct {
		name     string
		dirty    []string
		leaves   bool
		handedOn bool
	}{
		{name: "nothing", handedOn: true},
		{name: "rows and a sequence", dirty: []string{insertAudit, insertAudit}, handedOn: true},
		{name: "a changed seed row", dirty: []string{insertRevision, "update policy_head set revision = 1, validated_revision = 1, validated_at = now()"}, handedOn: true},
		{name: "a deleted seed row", dirty: []string{"delete from policy_head"}, handedOn: true},
		{name: "a seed row more", dirty: []string{"insert into oauth_issuer_keys (id, secret, state, eligible_at) values ('plant', decode(repeat('ab', 32), 'hex'), 'staged', now())"}, handedOn: true},
		{name: "a table of ten pages", dirty: []string{"insert into audit (kind, actor) select 'plant', repeat('handover', 100) from generate_series(1, 100)"}},
		{name: "a table", dirty: []string{"create table plant (id int)"}},
		{name: "a table of another schema", dirty: []string{"create schema plant", "create table plant.plant (id int)"}},
		{name: "a trigger", dirty: []string{"create trigger plant before insert on requests for each row execute function suppress_redundant_updates_trigger()"}},
		{name: "a trigger turned off and on", dirty: []string{"alter table audit disable trigger audit_append_only", "alter table audit enable trigger audit_append_only"}},
		{name: "a function body", dirty: []string{"create or replace function oauth_bootstrap_issuer_key() returns trigger language plpgsql as 'begin return new; end'"}},
		{name: "a column default", dirty: []string{"alter table audit alter column at set default '2000-01-01'"}},
		{name: "a dropped index", dirty: []string{"drop index audit_request"}},
		{name: "a sequence's start", dirty: []string{"alter table policy_revisions alter column revision restart with 500"}},
		{name: "planner statistics", dirty: []string{insertAudit, "analyze audit"}},
		{name: "a setting of the database", dirty: []string{"do $$ begin execute format('alter database %I set default_transaction_isolation = %L', current_database(), 'repeatable read'); end $$"}},
		{name: "a role", dirty: []string{"create role plant"}},
		{name: "a privilege", dirty: []string{"grant select on audit to public"}},
		{name: "a session", leaves: true},
	} {
		t.Run(plant.name, func(t *testing.T) {
			var before uint32
			var left *pgx.Conn
			var leftURL string
			if !t.Run("dirty", func(t *testing.T) {
				leftURL = URL(t)
				conn, err := pgx.Connect(testwait.Context(t), leftURL)
				if err != nil {
					t.Fatal(err)
				}
				before = oid(t, conn)
				exec(t, conn, plant.dirty...)
				if plant.leaves {
					left = conn
					return
				}
				_ = conn.Close(context.Background())
			}) {
				return
			}
			next := connect(t, URL(t))
			if handedOn := oid(t, next) == before; handedOn != plant.handedOn {
				t.Errorf("the next test's database is the one the planted test had: %t, want %t", handedOn, plant.handedOn)
			}
			if plant.name == "a role" {
				exec(t, next, "drop role plant")
			}
			if got := contents(t, next); got != want {
				t.Errorf("the next test's database is not the template: %s", firstDifference(want, got))
			}
			if left != nil {
				_ = left.Close(context.Background())
			}
			_, err := pgx.Connect(testwait.Context(t), leftURL)
			var refused *pgconn.PgError
			if !errors.As(err, &refused) || refused.Code != "3D000" {
				t.Errorf("the planted test's URL still opens a database: %v", err)
			}
		})
	}
}

func TestAResetThatDoesNotGiveTheSeedBackIsRefused(t *testing.T) {
	server, err := url.Parse(serverURL(t))
	if err != nil {
		t.Fatal(err)
	}
	URL(t)
	admin := adminPool(t)
	name := admin.Create(t, template(t, rawServerURL(t)), "broker_test")
	t.Cleanup(func() { admin.Drop(t, name) })
	ctx := testwait.Context(t)
	for _, broken := range []struct{ name, dirty, reports string }{
		{"a seed row", "update policy_head set validated_at = null, singleton = true", ""},
		{"a seed row that the reset writes wrong", "insert into oauth_issuer_keys (id, secret, state, eligible_at) values ('plant', decode(repeat('ab', 32), 'hex'), 'staged', now())", "rows of broker_test.oauth_issuer_keys"},
	} {
		conn, err := pgx.Connect(ctx, testdb.DatabaseURL(*server, name, "search_path="+testSchema))
		if err != nil {
			t.Fatal(err)
		}
		exec(t, conn, broken.dirty)
		_ = conn.Close(ctx)
		wrong := *databases.template
		wrong.seeds = nil
		for _, seed := range databases.template.seeds {
			if broken.reports != "" && strings.HasSuffix(broken.reports, seed.table) {
				seed.rows = nil
			}
			wrong.seeds = append(wrong.seeds, seed)
		}
		refused := wrong.reset(ctx, testdb.DatabaseURL(*server, name), 1<<31)
		if (broken.reports == "") != (refused == "") || !strings.Contains(refused, broken.reports) {
			t.Errorf("%s: the reset answered %q, want it to name %q", broken.name, refused, broken.reports)
		}
	}
}

func firstDifference(want, got string) string {
	w, g := strings.Split(want, "\n"), strings.Split(got, "\n")
	for i := range min(len(w), len(g)) {
		if w[i] != g[i] {
			return fmt.Sprintf("line %d: %s, want %s", i, g[i], w[i])
		}
	}
	return fmt.Sprintf("%d lines, want %d", len(g), len(w))
}

func TestHandoverCost(t *testing.T) {
	admin := adminPool(t)
	raw := rawServerURL(t)
	template := template(t, raw)
	server, err := url.Parse(serverURL(t))
	if err != nil {
		t.Fatal(err)
	}
	ctx := testwait.Context(t)
	const rounds = 20
	var copies, drops time.Duration
	for range rounds {
		began := time.Now()
		name := admin.Create(t, template, "broker_test")
		copies += time.Since(began)
		began = time.Now()
		admin.Drop(t, name)
		drops += time.Since(began)
	}
	URL(t)
	database := lent{name: admin.Create(t, template, "broker_test"), newestRole: 1 << 31}
	var hand, reset time.Duration
	for range rounds {
		conn, err := pgx.Connect(ctx, testdb.DatabaseURL(*server, database.name, "search_path="+testSchema))
		if err != nil {
			t.Fatal(err)
		}
		exec(t, conn, "insert into audit (kind, actor) values ('plant', 'handover')")
		_ = conn.Close(ctx)
		began := time.Now()
		if refused := databases.template.handOn(t, admin, *server, &database); refused != "" {
			t.Fatal(refused)
		}
		hand += time.Since(began)
		began = time.Now()
		if refused := databases.template.reset(ctx, testdb.DatabaseURL(*server, database.name), database.newestRole); refused != "" {
			t.Fatal(refused)
		}
		reset += time.Since(began)
	}
	admin.Drop(t, database.name)
	t.Logf("mean of %d: copy %v, drop %v, hand-over after one row %v, reset with nothing written %v", rounds, copies/rounds, drops/rounds, hand/rounds, reset/rounds)
}
