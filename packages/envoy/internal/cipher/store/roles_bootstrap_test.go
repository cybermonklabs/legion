package store

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"net/url"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/cipher/store/advisory"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/pgcluster"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

type preparedRoleFixture struct {
	admin *pgx.Conn
	dsn   string
}

// Every isolated cluster's fixture LOGINs share one password chosen per test
// binary, so no credential-shaped literal is committed.
var preparedFixturePassword = rand.Text()

// Each caller owns a native cluster, not just a database: missing-role and
// provider-name controls cannot affect a shared test server or another binary.
func preparedFixture(t *testing.T) preparedRoleFixture {
	t.Helper()
	server := pgcluster.Start(t, true)
	f := preparedRoleFixture{dsn: testdb.DatabaseOn(t, server.String(), "", "cipher_roles_fixture")}
	var err error
	f.admin, err = pgx.Connect(t.Context(), f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.admin.Close(context.Background()) })
	var version int
	if err := f.admin.QueryRow(t.Context(), `select current_setting('server_version_num')::integer`).Scan(&version); err != nil || version/10000 != 18 {
		t.Fatalf("required isolated PostgreSQL 18 fixture: version=%d error=%v", version, err)
	}
	f.exec(t, `create role cipher_migrate nologin; create role cipher_serving nologin;
		create role migration_login login password '`+preparedFixturePassword+`';
		create role serving_login login password '`+preparedFixturePassword+`';
		create role old_login login password '`+preparedFixturePassword+`';
		revoke all on schema public from public;
		grant usage,create on schema public to cipher_migrate;
		grant usage on schema public to cipher_serving;
		grant cipher_migrate to migration_login with inherit false,set true,admin false;
		grant cipher_serving to serving_login,old_login with inherit true,set true,admin false;`)
	// Derive CONNECT for the NOINHERIT LOGIN from the same policy as the fixture
	// writer. The existing rightsFixture additionally exercises that writer.
	data, err := DatabaseRightsJSON()
	if err != nil {
		t.Fatal(err)
	}
	var policy struct {
		Database struct {
			Migration []string `json:"migration"`
			Serving   []string `json:"serving"`
		} `json:"database"`
	}
	if err := json.Unmarshal(data, &policy); err != nil {
		t.Fatal(err)
	}
	var database string
	if err := f.admin.QueryRow(t.Context(), `select current_database()`).Scan(&database); err != nil {
		t.Fatal(err)
	}
	f.exec(t, "revoke all on database "+pgx.Identifier{database}.Sanitize()+" from public; grant "+strings.Join(policy.Database.Migration, ",")+" on database "+pgx.Identifier{database}.Sanitize()+" to cipher_migrate,migration_login; grant "+strings.Join(policy.Database.Serving, ",")+" on database "+pgx.Identifier{database}.Sanitize()+" to cipher_serving")
	return f
}

func (f preparedRoleFixture) exec(t *testing.T, sql string) {
	t.Helper()
	if _, err := f.admin.Exec(t.Context(), sql); err != nil {
		t.Fatal(err)
	}
}

func (f preparedRoleFixture) login(t *testing.T, name string) string {
	t.Helper()
	parsed, err := url.Parse(f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	parsed.User = url.UserPassword(name, preparedFixturePassword)
	q := parsed.Query()
	q.Set("pool_max_conns", "2")
	parsed.RawQuery = q.Encode()
	return parsed.String()
}

func TestMigrateRequiresPreparedRoles(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, defect, diagnostic string
	}{
		{"missing migration role", `drop owned by cipher_migrate; drop role cipher_migrate`, "cipher_migrate"},
		{"missing serving role", `drop owned by cipher_serving; drop role cipher_serving`, "cipher_serving"},
		{"denied SET ROLE", `revoke cipher_migrate from migration_login`, "migration_login cannot SET ROLE cipher_migrate"},
		{"unsafe fixed LOGIN", `alter role cipher_migrate login`, "cipher_migrate has unsafe attributes"},
		{"unsafe fixed SUPERUSER", `alter role cipher_migrate superuser`, "cipher_migrate has unsafe attributes"},
		{"unsafe fixed CREATEDB", `alter role cipher_serving createdb`, "cipher_serving has unsafe attributes"},
		{"unsafe fixed CREATEROLE", `alter role cipher_serving createrole`, "cipher_serving has unsafe attributes"},
		{"unsafe fixed REPLICATION", `alter role cipher_serving replication`, "cipher_serving has unsafe attributes"},
		{"unsafe fixed BYPASSRLS", `alter role cipher_serving bypassrls`, "cipher_serving has unsafe attributes"},
		{"unsafe fixed membership", `create role fixed_parent; grant fixed_parent to cipher_migrate with inherit false,set false,admin false`, "cipher_migrate has unsafe attributes or memberships"},
		{"old relation owner", `create table public.old_relation(id integer)`, "public.old_relation"},
		{"old sequence owner", `create sequence public.old_sequence`, "public.old_sequence"},
		{"old function owner", `create function public.old_function() returns integer language sql as 'select 1'`, "public.old_function()"},
		{"old type owner", `create type public.old_type as enum ('old')`, "public.old_type"},
		{"old collation owner", `create collation public.old_collation from pg_catalog."C"`, "public.old_collation"},
		{"unknown extension members", `create extension hstore with schema public`, "hstore"},
		{"old version table owner", `create table public.broker_schema_migrations(version integer primary key,applied_at timestamptz default now()); insert into public.broker_schema_migrations values(13,now())`, "public.broker_schema_migrations"},
		{"schema PUBLIC CREATE", `grant create on schema public to public`, "schema public PUBLIC CREATE"},
		{"schema migration CREATE missing", `revoke create on schema public from cipher_migrate`, "cipher_migrate CREATE"},
		{"schema serving USAGE missing", `revoke usage on schema public from cipher_serving`, "cipher_serving USAGE"},
		{"schema grant option", `grant create on schema public to cipher_migrate with grant option`, "unexpected CREATE for cipher_migrate"},
		{"schema application ownership", `alter schema public owner to cipher_migrate`, "schema public must remain administrator-owned"},
		{"database application ownership", `alter database $database owner to cipher_migrate`, "must remain administrator-owned"},
		{"database PUBLIC CONNECT", `grant connect on database $database to public`, "PUBLIC CONNECT"},
		{"database application CREATE", `grant create on database $database to cipher_serving`, "cipher_serving CREATE"},
		{"database login TEMPORARY", `grant temporary on database $database to migration_login`, "migration_login TEMPORARY"},
		{"database login grant option", `grant connect on database $database to migration_login with grant option`, "migration_login CONNECT"},
		{"delegated protection bypass", `grant set on parameter session_replication_role to cipher_serving`, "session_replication_role"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := preparedFixture(t)
			var database string
			if err := f.admin.QueryRow(t.Context(), `select current_database()`).Scan(&database); err != nil {
				t.Fatal(err)
			}
			f.exec(t, strings.ReplaceAll(row.defect, "$database", pgx.Identifier{database}.Sanitize()))
			before := completeRoleCatalogSnapshot(t, f.admin)
			m, err := OpenPreparedMigrations(t.Context(), f.login(t, "migration_login"))
			if m != nil {
				m.Close()
				t.Fatal("unprepared migration opened an execution pool")
			}
			if err == nil || !strings.HasPrefix(err.Error(), "cipher migration bootstrap required:") || !strings.Contains(err.Error(), row.diagnostic) {
				t.Fatalf("bootstrap refusal=%v, want prefix and %q", err, row.diagnostic)
			}
			if strings.Contains(err.Error(), preparedFixturePassword) || strings.Contains(err.Error(), "postgres://") {
				t.Fatal("bootstrap diagnostic disclosed connection data")
			}
			if after := completeRoleCatalogSnapshot(t, f.admin); !bytes.Equal(before, after) {
				t.Fatal("bootstrap refusal changed catalogs, ACLs, ownership, defaults or versions")
			}
		})
	}
	t.Run("empty prepared first migrate and repeated no-op", func(t *testing.T) {
		f := preparedFixture(t)
		m, err := OpenPreparedMigrations(t.Context(), f.login(t, "migration_login"))
		if err != nil {
			t.Fatal(err)
		}
		defer m.Close()
		if err := m.MigrateAll(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := CheckDatabaseRights(t.Context(), f.admin, "public"); err != nil {
			t.Fatal(err)
		}
		before := completeRoleCatalogSnapshot(t, f.admin)
		if err := m.MigrateAll(t.Context()); err != nil {
			t.Fatal(err)
		}
		if after := completeRoleCatalogSnapshot(t, f.admin); !bytes.Equal(before, after) {
			t.Fatal("a second prepared migration changed catalogs or versions")
		}
	})
}

// The complete application census is the production catalog enumerator. Include
// definitions/column ACLs/triggers/dependencies and cluster-wide authority too,
// not merely the one object or version row a refusal is expected to mention.
func completeRoleCatalogSnapshot(t *testing.T, db rightsQuerier) []byte {
	t.Helper()
	snapshot := map[string]json.RawMessage{}
	queries := map[string]string{
		"objects":             `select coalesce(jsonb_agg(v order by v::text),'[]'::jsonb) from (` + databaseRightsCatalog + `) q(v)`,
		"roles":               `select coalesce(jsonb_agg(to_jsonb(r) order by r.rolname),'[]'::jsonb) from pg_catalog.pg_roles r`,
		"memberships":         `select coalesce(jsonb_agg(to_jsonb(m) order by m.roleid,m.member,m.grantor),'[]'::jsonb) from pg_catalog.pg_auth_members m`,
		"database":            `select to_jsonb(d) from pg_catalog.pg_database d where datname=current_database()`,
		"schemas":             `select jsonb_agg(to_jsonb(n) order by n.oid) from pg_catalog.pg_namespace n`,
		"defaults":            `select coalesce(jsonb_agg(to_jsonb(d) order by d.oid),'[]'::jsonb) from pg_catalog.pg_default_acl d`,
		"parameters":          `select coalesce(jsonb_agg(to_jsonb(p) order by p.oid),'[]'::jsonb) from pg_catalog.pg_parameter_acl p`,
		"extensions":          `select jsonb_agg(to_jsonb(e) order by e.oid) from pg_catalog.pg_extension e`,
		"role_settings":       `select coalesce(jsonb_agg(to_jsonb(s) order by s.setdatabase,s.setrole),'[]'::jsonb) from pg_catalog.pg_db_role_setting s`,
		"dependencies":        `select jsonb_agg(to_jsonb(d) order by d.classid,d.objid,d.objsubid,d.refclassid,d.refobjid,d.refobjsubid,d.deptype) from pg_catalog.pg_depend d`,
		"shared_dependencies": `select coalesce(jsonb_agg(to_jsonb(d) order by d.dbid,d.classid,d.objid,d.objsubid,d.refclassid,d.refobjid,d.deptype),'[]'::jsonb) from pg_catalog.pg_shdepend d`,
	}
	for _, table := range []string{"pg_class", "pg_proc", "pg_type", "pg_operator", "pg_opclass", "pg_opfamily", "pg_collation", "pg_conversion", "pg_ts_config", "pg_ts_dict", "pg_statistic_ext", "pg_cast", "pg_attribute", "pg_attrdef", "pg_constraint", "pg_trigger", "pg_rewrite", "pg_description"} {
		queries[table] = "select coalesce(jsonb_agg(to_jsonb(c) order by to_jsonb(c)::text),'[]'::jsonb) from pg_catalog." + table + " c"
	}
	for name, query := range queries {
		var data []byte
		var err error
		if name == "objects" {
			err = db.QueryRow(t.Context(), query, "public").Scan(&data)
		} else {
			err = db.QueryRow(t.Context(), query).Scan(&data)
		}
		if err != nil {
			t.Fatalf("snapshot %s: %v", name, err)
		}
		snapshot[name] = data
	}
	var present bool
	if err := db.QueryRow(t.Context(), `select pg_catalog.to_regclass('public.broker_schema_migrations') is not null`).Scan(&present); err != nil {
		t.Fatal(err)
	}
	if present {
		var data []byte
		if err := db.QueryRow(t.Context(), `select coalesce(jsonb_agg(to_jsonb(v) order by v.version),'[]'::jsonb) from public.broker_schema_migrations v`).Scan(&data); err != nil {
			t.Fatal(err)
		}
		snapshot["versions"] = data
	}
	data, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestMigrateUsesTheMigrationRoleOnEveryExecutionConnection(t *testing.T) {
	t.Parallel()
	f := preparedFixture(t)
	parsed, err := url.Parse(f.login(t, "migration_login"))
	if err != nil {
		t.Fatal(err)
	}
	parsed.User = url.User("migration_login") // Only the minter can supply SCRAM's password.
	q := parsed.Query()
	q.Set("role", "nonexistent_url_role")
	q.Set("options", `-c role=nonexistent_options_role -crole=also_absent --role=still_absent -c application_name=prepared\ migration`)
	q.Set("pool_max_conns", "1")
	// pgx reads a query value's + as a plus, as libpq does, so spaces go as %20.
	parsed.RawQuery = strings.ReplaceAll(q.Encode(), "+", "%20")
	if unminted, err := Open(t.Context(), parsed.String(), migrationStartupRole("none")); err == nil {
		unminted.Close()
		t.Fatal("the required SCRAM fixture accepted the migration LOGIN without its minted password")
	}
	minter := &fakeMinter{token: preparedFixturePassword}
	trace := &migrationRoleTrace{}
	m, err := OpenPreparedMigrations(t.Context(), parsed.String(), WithTokenMinter(minter.mint), func(c *pgxpool.Config) { c.ConnConfig.Tracer = trace })
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	t.Run("fresh startup Pin PinSession DISCARD ALL and redial", func(t *testing.T) {
		for _, reset := range []string{"fresh", "pin", "pin session", "discard all", "redial"} {
			conn, err := m.store.Pool.Acquire(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			switch reset {
			case "pin":
				err = pgx.BeginFunc(t.Context(), conn.Conn(), func(tx pgx.Tx) error {
					if _, err := tx.Exec(t.Context(), `set local role none`); err != nil {
						return err
					}
					if err := pgmigrate.Pin(t.Context(), tx); err != nil {
						return err
					}
					assertMigrationIdentity(t, tx)
					return nil
				})
			case "pin session":
				_, err = conn.Exec(t.Context(), `set role none`)
				if err == nil {
					err = pgmigrate.PinSession(t.Context(), conn.Conn())
				}
			case "discard all":
				_, err = conn.Exec(t.Context(), `set role none`)
				if err == nil {
					err = pgmigrate.ResetSession(t.Context(), conn.Conn())
				}
			}
			if err != nil {
				conn.Release()
				t.Fatal(err)
			}
			assertMigrationIdentity(t, conn)
			if reset == "redial" {
				if err := conn.Hijack().Close(t.Context()); err != nil {
					t.Fatal(err)
				}
				next, err := m.store.Pool.Acquire(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				assertMigrationIdentity(t, next)
				next.Release()
			} else {
				conn.Release()
			}
		}
	})
	files := fstest.MapFS{
		"migrations/0001_role_execution.up.sql": {Data: []byte(`
create table role_execution(phase text,login name default session_user,identity name default current_user);
insert into role_execution(phase) values('transactional');
create sequence role_execution_seq;
create function role_execution_value() returns integer language sql as 'select 1';
create function record_execution_role() returns trigger language plpgsql as $$begin
 insert into role_execution(phase) values('version:'||new.version); return new; end$$;
create trigger record_execution_role before insert on broker_schema_migrations for each row execute function record_execution_role();
set role none;`)},
		"migrations/0002_role_execution_index.up.sql": {Data: []byte("-- pgmigrate:non-transactional\ncreate index concurrently if not exists role_execution_phase_idx on role_execution(phase);")},
		"migrations/0003_next_execution.up.sql":       {Data: []byte(`create table next_execution(id integer); create sequence next_execution_seq; create function next_execution_value() returns integer language sql as 'select 2'; insert into role_execution(phase) values('next transactional');`)},
	}
	t.Run("transactional concurrent index and every version write", func(t *testing.T) {
		if err := m.store.migrateAll(t.Context(), files); err != nil {
			t.Fatal(err)
		}
		var recorded int
		if err := f.admin.QueryRow(t.Context(), `select count(*) from public.role_execution where login='migration_login' and identity='cipher_migrate'`).Scan(&recorded); err != nil || recorded != 5 {
			t.Fatalf("execution/version role observations=%d error=%v, want 5", recorded, err)
		}
		var wrong []string
		if err := f.admin.QueryRow(t.Context(), databaseRightsObjects+`select coalesce(array_agg(name order by name),'{}') from objects where owner<>0 and owner<>(select oid from pg_catalog.pg_roles where rolname='cipher_migrate')`, "public").Scan(&wrong); err != nil || len(wrong) != 0 {
			t.Fatalf("execution owners=%v error=%v", wrong, err)
		}
	})
	t.Run("lock watch redials with a fresh minter and startup role", func(t *testing.T) {
		holder, err := f.admin.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer holder.Rollback(context.Background())
		if _, err := holder.Exec(t.Context(), `lock table public.role_execution in access share mode`); err != nil {
			t.Fatal(err)
		}
		// The execution backend is already authenticated with the old token.
		// Every diagnostic connection must now mint the replacement token.
		other, err := pgx.Connect(t.Context(), f.dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer other.Close(context.Background())
		if _, err := other.Exec(t.Context(), `alter role migration_login password 'rotated-migration-token'`); err != nil {
			t.Fatal(err)
		}
		minter.set("rotated-migration-token")
		m.store.locking.Timeout = time.Minute
		trace.mu.Lock()
		trace.watchPIDs = nil // Earlier completed migrations cannot satisfy this watch's proof.
		trace.mu.Unlock()
		files["migrations/0004_watched.up.sql"] = &fstest.MapFile{Data: []byte(`alter table role_execution add column watched integer`)}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- m.store.migrateAll(ctx, files) }()
		// The migration waits on the holder's lock until this test ends it, so a migration that
		// returns earlier has failed and leaves no watch to wait for: each wait below ends when
		// it returns, and fails with what it returned.
		migrationReturned := func(before string) {
			select {
			case err := <-done:
				t.Fatalf("the watched migration returned before %s: %v", before, err)
			default:
			}
		}
		first := testwait.Until(t, "the role-bound lock watch's first authenticated read", func() (uint32, bool) {
			if pids := trace.watches(); len(pids) != 0 {
				return pids[0], true
			}
			migrationReturned("its lock watch's first authenticated read")
			return 0, false
		})
		var terminated bool
		if err := other.QueryRow(t.Context(), `select pg_catalog.pg_terminate_backend($1)`, first).Scan(&terminated); err != nil || !terminated {
			t.Fatalf("terminate the actual lock-watch backend %d: terminated=%v error=%v", first, terminated, err)
		}
		testwait.Until(t, "the role-bound lock watch's authenticated redial", func() (bool, bool) {
			for _, pid := range trace.watches() {
				if pid != first {
					return true, true
				}
			}
			migrationReturned("its lock watch's authenticated redial")
			return false, false
		})
		if err := holder.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := testwait.Receive(t, "the watched migration to complete", done); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("all authenticated connections and denied serving SET ROLE", func(t *testing.T) {
		trace.mu.Lock()
		defer trace.mu.Unlock()
		if len(trace.identities) < 5 {
			t.Fatalf("only %d connection identity observations", len(trace.identities))
		}
		for i, identity := range trace.identities {
			want := "cipher_migrate"
			if i == 0 { // The first connection is the LOGIN-only read-only probe.
				want = "migration_login"
			}
			if identity.login != "migration_login" || identity.current != want || identity.err != nil {
				t.Errorf("connection %d: %+v, want migration_login/%s", i, identity, want)
			}
		}
		if got := len(minter.minted()); got != len(trace.identities) {
			t.Errorf("%d token mints for %d successful authenticated connections", got, len(trace.identities))
		}
		serving, err := Open(t.Context(), f.login(t, "serving_login"))
		if err != nil {
			t.Fatal(err)
		}
		defer serving.Close()
		_, err = serving.Pool.Exec(t.Context(), `set role cipher_migrate`)
		requireRightsSQLState(t, err, "42501")
	})
}

func assertMigrationIdentity(t *testing.T, db rightsQuerier) {
	t.Helper()
	var login, current, application string
	if err := db.QueryRow(t.Context(), `select session_user::text,current_user::text,current_setting('application_name')`).Scan(&login, &current, &application); err != nil {
		t.Fatal(err)
	}
	if login != "migration_login" || current != "cipher_migrate" || application != "prepared migration" {
		t.Fatalf("execution identity=%s/%s application=%q", login, current, application)
	}
}

type migrationRoleTrace struct {
	mu         sync.Mutex
	identities []migrationRoleIdentity
	watchPIDs  []uint32
}

type migrationRoleIdentity struct {
	login, current string
	err            error
}

func (r *migrationRoleTrace) TraceConnectStart(ctx context.Context, _ pgx.TraceConnectStartData) context.Context {
	return ctx
}

func (r *migrationRoleTrace) TraceConnectEnd(ctx context.Context, data pgx.TraceConnectEndData) {
	identity := migrationRoleIdentity{err: data.Err}
	if data.Err == nil {
		identity.err = data.Conn.QueryRow(ctx, `select session_user::text,current_user::text`).Scan(&identity.login, &identity.current)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.identities = append(r.identities, identity)
}

func (r *migrationRoleTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "pg_blocking_pids") {
		r.mu.Lock()
		r.watchPIDs = append(r.watchPIDs, conn.PgConn().PID())
		r.mu.Unlock()
	}
	return ctx
}

func (r *migrationRoleTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *migrationRoleTrace) watches() []uint32 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]uint32(nil), r.watchPIDs...)
}

var _ pgx.ConnectTracer = (*migrationRoleTrace)(nil)

// The expansion's contained resource tests use their external PostgreSQL service.
// Reuse the canonical fixture bootstrap under storetest's server-wide lock.
func preparedExpansionStore(t *testing.T) *Store {
	t.Helper()
	ctx := t.Context()
	config, err := pgx.ParseConfig(testServerURL(t))
	if err != nil {
		t.Fatal(err)
	}
	config.Database = "postgres"
	control, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	release, err := advisory.Hold(ctx, control, advisory.StoretestTemplate())
	if err != nil {
		control.Close(context.Background())
		t.Fatal(err)
	}
	command := exec.CommandContext(ctx, "python3", "roles_generate.py", "--fixed-roles-sql")
	body, err := command.Output()
	if err == nil {
		_, err = control.Exec(ctx, string(body))
	}
	unlockErr := release(context.Background())
	if err != nil || unlockErr != nil {
		control.Close(context.Background())
		t.Fatalf("canonical fixed-role bootstrap: %v, unlock: %v", err, unlockErr)
	}
	login := "expansion_migrate_" + rand.Text()
	if _, err := control.Exec(ctx, "create role "+pgx.Identifier{login}.Sanitize()+" login noinherit password '"+preparedFixturePassword+"'; grant cipher_migrate to "+pgx.Identifier{login}.Sanitize()+" with inherit false,set true,admin false"); err != nil {
		control.Close(context.Background())
		t.Fatal(err)
	}
	control.Close(context.Background())
	// Registered before the database so its ACL dependency disappears first.
	t.Cleanup(func() {
		control, err := pgx.ConnectConfig(context.Background(), config)
		if err != nil {
			t.Error(err)
			return
		}
		defer control.Close(context.Background())
		if _, err := control.Exec(context.Background(), "drop role "+pgx.Identifier{login}.Sanitize()); err != nil {
			t.Error(err)
		}
	})
	dsn := testDatabaseURL(t)
	admin, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	policy, err := DatabaseRightsPolicy()
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	database := pgx.Identifier{strings.TrimPrefix(parsed.Path, "/")}.Sanitize()
	if _, err := admin.Pool.Exec(ctx, "revoke all on schema public from public; grant usage,create on schema public to cipher_migrate; grant usage on schema public to cipher_serving; revoke all on database "+database+" from public; grant "+strings.Join(policy.Database.Migration, ",")+" on database "+database+" to cipher_migrate,"+pgx.Identifier{login}.Sanitize()+"; grant "+strings.Join(policy.Database.Serving, ",")+" on database "+database+" to cipher_serving"); err != nil {
		t.Fatal(err)
	}
	parsed.User = url.UserPassword(login, preparedFixturePassword)
	migration, err := OpenPreparedMigrations(ctx, parsed.String())
	if err != nil {
		t.Fatal(err)
	}
	err = migration.MigrateAll(ctx)
	migration.Close()
	if err != nil {
		t.Fatal(err)
	}
	return admin
}
