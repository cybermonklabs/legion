package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testpg/pgcluster"
	"github.com/sjawhar/envoy/internal/testport"
)

func TestMain(m *testing.M) {
	os.Exit(cmdtest.Run(func() int { return pgcluster.Main(m) }))
}

// Inventory every catalog object before testing any ACL. An unclassified relation,
// routine, type, extension member, index or automatic type is a policy failure.
func TestEveryCipherObjectHasOnlyItsRequiredACL(t *testing.T) {
	t.Parallel()
	fixture := rightsFixture(t)
	if err := CheckDatabaseRights(t.Context(), fixture.admin, "public"); err != nil {
		t.Fatal(err)
	}
	for _, defect := range []string{
		`create table public.uninventoried_cipher_object(id integer)`,
		`create view public.uninventoried_cipher_view as select 1 id`,
		`create materialized view public.uninventoried_cipher_materialized as select 1 id`,
		`create type public.uninventoried_cipher_type as enum ('unknown')`,
		`create procedure public.uninventoried_cipher_procedure() language sql as 'select 1'`,
		`create collation public.uninventoried_cipher_collation from pg_catalog."C"`,
		`create operator public.=== (leftarg=integer,rightarg=integer,function=pg_catalog.int4eq)`,
		`create statistics public.uninventoried_cipher_statistics on kind,actor from public.audit`,
		`create text search configuration public.uninventoried_cipher_search (copy=pg_catalog.simple)`,
		`alter function public.broker_outage_since(timestamptz) security definer`,
		`grant all on public.requests to cipher_serving`,
		`grant execute on function public.refuse_audit_change() to public`,
		`alter default privileges for role cipher_migrate in schema public grant all on tables to cipher_serving`,
	} {
		t.Run(defect, func(t *testing.T) {
			tx, err := fixture.admin.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background())
			if _, err := tx.Exec(t.Context(), defect); err != nil {
				t.Fatal(err)
			}
			if err := CheckDatabaseRights(t.Context(), tx, "public"); err == nil {
				t.Fatal("catalog comparison accepted the planted policy defect")
			}
		})
	}
}

func TestDatabaseRightsCommandMatchesTheMigrationPolicy(t *testing.T) {
	t.Parallel()
	fixture := rightsFixture(t)
	// The store package's leg drives the real command too, offline as the command's own test runs
	// it (cmd/cipherd's TestDatabaseRightsCommandIsOffline): offlineDatabaseRights below.
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "broker", Dir: "../../../cmd/cipherd", Target: ".", Env: append(os.Environ(), "GOWORK=off")})
	actual := offlineDatabaseRights(t, binary)
	want, err := DatabaseRightsJSON()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(actual, want) {
		t.Fatal("compiled command differs from this migration policy")
	}
	migration, err := RenderDatabaseRightsMigration()
	if err != nil {
		t.Fatal(err)
	}
	// Today's full emitter and historical snapshots must converge through their
	// actual catalog effects. A later policy need not equal an earlier snapshot.
	tx, err := fixture.admin.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), "set local role cipher_migrate; "+string(migration)); err != nil {
		tx.Rollback(context.Background())
		t.Fatal(err)
	}
	if err := CheckDatabaseRights(t.Context(), tx, "public"); err != nil {
		tx.Rollback(context.Background())
		t.Fatal(err)
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := CheckDatabaseRights(t.Context(), fixture.admin, "public"); err != nil {
		t.Fatal(err)
	}
	for _, mutation := range []func(map[string]any){
		func(p map[string]any) { p["format"] = "unknown" },
		func(p map[string]any) { p["objects"] = []any{} },
		func(p map[string]any) { p["source_schema"] = "broker_test" },
		func(p map[string]any) { p["objects"].([]any)[0].(map[string]any)["serving"] = []string{"TRUNCATE"} },
		func(p map[string]any) { p["unrecognized"] = true },
		func(p map[string]any) { p["migration_set_digest"] = strings.Repeat("0", 64) },
	} {
		var policy map[string]any
		if err := json.Unmarshal(want, &policy); err != nil {
			t.Fatal(err)
		}
		mutation(policy)
		bad, err := json.Marshal(policy)
		if err != nil {
			t.Fatal(err)
		}
		if out, err := fixture.prepare(t, bad).CombinedOutput(); err == nil {
			t.Fatalf("preparation accepted a malformed or unknown inventory: %s", out)
		}
	}
	for _, bad := range [][]byte{
		[]byte("{"),
		append(bytes.Clone(want), []byte("{}")...),
		bytes.Replace(want, []byte(`"format":"cipher-database-rights/1"`), []byte(`"format":"cipher-database-rights/1","format":"cipher-database-rights/1"`), 1),
	} {
		if out, err := fixture.prepare(t, bad).CombinedOutput(); err == nil {
			t.Fatalf("preparation accepted malformed or duplicate-key JSON: %s", out)
		}
	}
	duplicateLogin := fixture.prepare(t, want)
	for i, arg := range duplicateLogin.Args {
		if arg == "--migrate-login" {
			duplicateLogin.Args[i+1] = fixture.old
		}
	}
	if out, err := duplicateLogin.CombinedOutput(); err == nil {
		t.Fatalf("preparation accepted duplicate logins: %s", out)
	}
	if err := CheckDatabaseRights(t.Context(), fixture.admin, "public"); err != nil {
		t.Fatalf("refused reader changed prepared rights: %v", err)
	}
	t.Run("one validated schema binding", func(t *testing.T) {
		f := preparedFixture(t)
		f.exec(t, `create schema broker_test; revoke all on schema broker_test from public; grant usage,create on schema broker_test to cipher_migrate; grant usage on schema broker_test to cipher_serving`)
		dsn, err := url.Parse(f.login(t, "migration_login"))
		if err != nil {
			t.Fatal(err)
		}
		query := dsn.Query()
		query.Set("search_path", "broker_test")
		dsn.RawQuery = query.Encode()
		m, err := OpenPreparedMigrations(t.Context(), dsn.String())
		if err != nil {
			t.Fatal(err)
		}
		defer m.Close()
		if err := m.MigrateAll(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := CheckDatabaseRights(t.Context(), f.admin, "broker_test"); err != nil {
			t.Fatal(err)
		}
		if err := CheckDatabaseRights(t.Context(), f.admin, "unrecognized_fixture_schema"); err == nil {
			t.Fatal("accepted an unvalidated schema binding")
		}
	})
	t.Run("unknown catalog object rolls preparation back", func(t *testing.T) {
		if _, err := fixture.admin.Exec(t.Context(), `create table public.uninventoried_preparation_object(id integer)`); err != nil {
			t.Fatal(err)
		}
		defer fixture.admin.Exec(context.Background(), `drop table public.uninventoried_preparation_object`)
		before := rightsCatalogSnapshot(t, fixture.admin)
		if out, err := fixture.prepare(t, want).CombinedOutput(); err == nil {
			t.Fatalf("preparation accepted an unknown application object: %s", out)
		}
		if after := rightsCatalogSnapshot(t, fixture.admin); !bytes.Equal(before, after) {
			t.Fatal("refused preparation changed application owners or ACLs")
		}
	})
}

// offlineDatabaseRights runs binary's database-rights command as an offline command runs and
// answers what it wrote to stdout, failing the test unless it exited 0 and wrote nothing to
// stderr. Its environment holds HOME, PATH and three addresses it must never use:
// BROKER_DATABASE_URL, HTTP_PROXY and HTTPS_PROXY each name a loopback listener of the test's own,
// which must take no connection. Where an unprivileged user may make a network namespace
// (`unshare -r -n true` succeeds), the command runs in one of its own, with no interface up, so a
// connection to any address fails it; where one may not, as on a runner whose AppArmor refuses
// unprivileged user namespaces, the listener alone is the proof. No container runtime is needed.
func offlineDatabaseRights(t *testing.T, binary string) []byte {
	t.Helper()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	address := listener.Addr().String()
	command := []string{binary, "database-rights"}
	if exec.CommandContext(t.Context(), "unshare", "-r", "-n", "true").Run() == nil {
		command = append([]string{"unshare", "-r", "-n"}, command...)
	}
	t.Logf("database-rights runs as %q", command)
	cmd := exec.CommandContext(t.Context(), command[0], command[1:]...)
	cmd.Env = []string{
		"HOME=" + t.TempDir(),
		"PATH=" + os.Getenv("PATH"),
		"BROKER_DATABASE_URL=postgres://offline@" + address + "/offline",
		"HTTP_PROXY=http://" + address,
		"HTTPS_PROXY=http://" + address,
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	data, err := cmd.Output()
	if err != nil {
		t.Fatalf("offline database-rights: %v\n%s", err, &stderr)
	}
	if stderr.Len() != 0 {
		t.Fatalf("offline command wrote stderr: %s", &stderr)
	}
	if n := acceptedBeforeMarker(t, listener); n != 0 {
		t.Fatalf("offline database-rights opened %d connections to the addresses its environment names", n)
	}
	return data
}

// acceptedBeforeMarker counts the connections listener's queue holds ahead of one the test opens
// now. A connection the command opened was queued before the command exited, so ahead of the
// marker, and the queue hands connections out in the order they arrived: nothing waits on time.
func acceptedBeforeMarker(t *testing.T, listener net.Listener) int {
	t.Helper()
	marker, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer marker.Close()
	for count := 0; ; count++ {
		accepted, err := listener.Accept()
		if err != nil {
			t.Fatal(err)
		}
		from := accepted.RemoteAddr().String()
		accepted.Close()
		if from == marker.LocalAddr().String() {
			return count
		}
	}
}

func TestTheServingRoleCannotChangeAuditOrItsTrigger(t *testing.T) {
	t.Parallel()
	fixture := rightsFixture(t)
	for _, statement := range []string{
		`update public.audit set actor = 'changed'`,
		`delete from public.audit`,
		`truncate public.audit`,
		`alter table public.audit add column forbidden integer`,
		`drop trigger audit_append_only on public.audit`,
		`alter table public.audit disable trigger audit_append_only`,
	} {
		t.Run(statement, func(t *testing.T) {
			tx, err := fixture.admin.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background())
			if _, err := tx.Exec(t.Context(), "set local role "+pgx.Identifier{fixture.serving}.Sanitize()); err != nil {
				t.Fatal(err)
			}
			var id int64
			if err := tx.QueryRow(t.Context(), `insert into public.audit(kind,actor,detail) values ('grant.used','session:roles-test','{}') returning id`).Scan(&id); err != nil {
				t.Fatal(err)
			}
			var actor string
			if err := tx.QueryRow(t.Context(), `select actor from public.audit where id=$1`, id).Scan(&actor); err != nil || actor != "session:roles-test" {
				t.Fatalf("audit read: %q, %v", actor, err)
			}
			_, err = tx.Exec(t.Context(), statement)
			requireRightsSQLState(t, err, "42501")
		})
	}
	// The owner can remove the trigger: refusing everybody cannot satisfy this test.
	tx, err := fixture.admin.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(t.Context(), `set local role cipher_migrate; drop trigger audit_append_only on public.audit`); err != nil {
		t.Fatal(err)
	}
}

func TestFutureObjectsKeepServingRightsWithoutOwnership(t *testing.T) {
	t.Parallel()
	fixture := rightsFixture(t)
	for _, suffix := range []string{"first", "next"} {
		tx, err := fixture.admin.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		func() {
			defer tx.Rollback(context.Background())
			for _, sql := range []string{
				`set local role cipher_migrate`,
				`create table public.future_` + suffix + `(id integer)`,
				`create sequence public.future_` + suffix + `_seq`,
				`create function public.future_` + suffix + `() returns integer language sql as 'select 1'`,
			} {
				if _, err := tx.Exec(t.Context(), sql); err != nil {
					t.Fatal(err)
				}
			}
			for _, query := range []string{
				`select has_table_privilege('cipher_serving','public.future_` + suffix + `','SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER,MAINTAIN')`,
				`select has_sequence_privilege('cipher_serving','public.future_` + suffix + `_seq','USAGE,SELECT,UPDATE')`,
				`select has_function_privilege('cipher_serving','public.future_` + suffix + `()','EXECUTE')`,
			} {
				var granted bool
				if err := tx.QueryRow(t.Context(), query).Scan(&granted); err != nil {
					t.Fatal(err)
				}
				if granted {
					t.Fatal("future object received premature serving rights")
				}
			}
			// A creating migration grants only its new object's required operations.
			if _, err := tx.Exec(t.Context(), `grant select,insert on public.future_`+suffix+` to cipher_serving; grant usage on sequence public.future_`+suffix+`_seq to cipher_serving; grant execute on function public.future_`+suffix+`() to cipher_serving; set local role `+pgx.Identifier{fixture.old}.Sanitize()); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(t.Context(), `insert into public.future_`+suffix+` values (1); select * from public.future_`+suffix+`; select nextval('public.future_`+suffix+`_seq'); select public.future_`+suffix+`()`); err != nil {
				t.Fatal(err)
			}
			var owns bool
			if err := tx.QueryRow(t.Context(), `select pg_has_role(current_user, 'cipher_migrate', 'MEMBER')`).Scan(&owns); err != nil || owns {
				t.Fatalf("compatibility login reaches owner: %v, %v", owns, err)
			}
		}()
	}
}

func requireRightsSQLState(t *testing.T, err error, want string) {
	t.Helper()
	var pgerr *pgconn.PgError
	if !errors.As(err, &pgerr) || pgerr.Code != want {
		t.Fatalf("operation error = %v; want SQLSTATE %s", err, want)
	}
}

type databaseRightsFixture struct {
	admin                            *pgx.Conn
	dsn, old, migrate, serving       string
	migrationDSN, servingDSN, oldDSN string
}

func (f databaseRightsFixture) prepare(t *testing.T, inventory []byte) *exec.Cmd {
	t.Helper()
	path := filepath.Join(t.TempDir(), "rights.json")
	if err := os.WriteFile(path, inventory, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "bash", "../../../scripts/prepare-cipher-roles-fixture.sh", "--admin-dsn-env", "CIPHER_ROLES_FIXTURE_ADMIN_DSN", "--inventory", path, "--old-login", f.old, "--migrate-login", f.migrate, "--serving-login", f.serving)
	cmd.Env = append(os.Environ(), "CIPHER_ROLES_FIXTURE_ADMIN_DSN="+f.dsn)
	return cmd
}

func rightsFixture(t *testing.T) databaseRightsFixture {
	t.Helper()
	prepared := preparedFixture(t)
	f := databaseRightsFixture{
		admin: prepared.admin, dsn: prepared.dsn, old: "old_login", migrate: "migration_login", serving: "serving_login",
		migrationDSN: prepared.login(t, "migration_login"), servingDSN: prepared.login(t, "serving_login"), oldDSN: prepared.login(t, "old_login"),
	}
	migration, err := OpenPreparedMigrations(t.Context(), f.migrationDSN)
	if err != nil {
		t.Fatal(err)
	}
	if err := migration.MigrateAll(t.Context()); err != nil {
		migration.Close()
		t.Fatal(err)
	}
	migration.Close()
	// Exercise the real fixture writer's ownership handover, not just its ACLs.
	policy, err := DatabaseRightsPolicy()
	if err != nil {
		t.Fatal(err)
	}
	for _, object := range policy.Objects {
		if _, err := f.admin.Exec(t.Context(), "alter "+object.SQLKind()+" "+object.Qualified("public")+" owner to "+pgx.Identifier{f.old}.Sanitize()); err != nil {
			t.Fatal(err)
		}
	}
	inventory, err := DatabaseRightsJSON()
	if err != nil {
		t.Fatal(err)
	}
	if out, err := f.prepare(t, inventory).CombinedOutput(); err != nil {
		t.Fatalf("prepare fixture: %v\n%s", err, out)
	}
	if err := CheckDatabaseRights(t.Context(), f.admin, "public"); err != nil {
		t.Fatal(err)
	}
	migration, err = OpenPreparedMigrations(t.Context(), f.migrationDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer migration.Close()
	if err := migration.MigrateAll(t.Context()); err != nil {
		t.Fatal(err)
	}
	return f
}

// Each operation is a source-backed statement shape, executed with and without
// its one supplying grant. Missing witnesses fail, including newly added grants.
func TestEachServingGrantHasARequiredOperation(t *testing.T) {
	t.Parallel()
	fixture := rightsFixture(t)
	policy, err := DatabaseRightsPolicy()
	if err != nil {
		t.Fatal(err)
	}
	for _, object := range policy.Objects {
		operations := servingGrantOperations(t, object)
		if len(operations) != len(object.Serving) {
			t.Fatalf("%s: %d witnesses for %d rights", object.Identity, len(operations), len(object.Serving))
		}
		for _, operation := range operations {
			t.Run(object.Identity+"/"+operation.Privilege, func(t *testing.T) {
				if !slices.Contains(object.Serving, operation.Privilege) {
					t.Fatal("witness has no corresponding grant")
				}
				for _, remove := range []bool{false, true} {
					tx, err := fixture.admin.Begin(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					func() {
						defer tx.Rollback(context.Background())
						if operation.Setup != "" {
							if _, err := tx.Exec(t.Context(), operation.Setup); err != nil {
								t.Fatal(err)
							}
						}
						if remove {
							if _, err := tx.Exec(t.Context(), fmt.Sprintf("revoke %s on %s %s from cipher_serving", operation.Privilege, object.SQLKind(), object.Qualified("public"))); err != nil {
								t.Fatal(err)
							}
						}
						if _, err := tx.Exec(t.Context(), "set local role "+pgx.Identifier{fixture.serving}.Sanitize()); err != nil {
							t.Fatal(err)
						}
						tag, err := tx.Exec(t.Context(), operation.SQL)
						if remove {
							requireRightsSQLState(t, err, "42501")
						} else if err != nil {
							t.Fatalf("required operation: %v", err)
						} else if tag.RowsAffected() == 0 {
							t.Fatal("required operation executed without reading, locking or changing its fixture row")
						}
					}()
				}
			})
		}
	}
}

func TestServingCannotAssumeMigrationAuthority(t *testing.T) {
	t.Parallel()
	fixture := rightsFixture(t)
	for name, dsn := range map[string]string{"old login": fixture.oldDSN, "serving login": fixture.servingDSN} {
		t.Run(name, func(t *testing.T) {
			st, err := Open(t.Context(), dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			if err := st.CheckServingAuthority(t.Context()); err != nil {
				t.Fatal(err)
			}
			tx, err := st.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background())
			var unsafe bool
			if err := tx.QueryRow(t.Context(), `select has_schema_privilege(current_user,'public','CREATE')
				or has_database_privilege(current_user,current_database(),'CREATE,TEMPORARY')
				or pg_has_role(current_user,'cipher_migrate','USAGE')
				or pg_has_role(current_user,'cipher_migrate','SET')
				or pg_has_role(current_user,'cipher_migrate','MEMBER WITH ADMIN OPTION')`).Scan(&unsafe); err != nil {
				t.Fatal(err)
			}
			if unsafe {
				t.Fatal("restricted login retains migration authority")
			}
			if _, err := tx.Exec(t.Context(), `set local role cipher_serving; select applied_at from public.broker_schema_migrations where version=13`); err != nil {
				t.Fatal(err)
			}
			_, err = tx.Exec(t.Context(), `set local role cipher_migrate`)
			requireRightsSQLState(t, err, "42501")
		})
	}
	t.Run("reachable authority matrix", testServingAuthorityMatrix)
}

func rightsCatalogSnapshot(t *testing.T, db rightsQuerier) []byte {
	t.Helper()
	var data []byte
	query := `select coalesce(jsonb_agg(catalog.object order by catalog.object->>'kind',catalog.object->>'name',catalog.object->>'arguments'),'[]'::jsonb) from (` + databaseRightsCatalog + `) catalog(object)`
	if err := db.QueryRow(t.Context(), query, "public").Scan(&data); err != nil {
		t.Fatal(err)
	}
	return data
}
