package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testpg/pgcluster"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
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
	// The store package's CI leg drives the real command too. The command test
	// adds the network-disabled container boundary in its own CI leg.
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "broker", Dir: "../../../cmd/cipherd", Target: ".", Env: append(os.Environ(), "GOWORK=off")})
	cmd := exec.CommandContext(t.Context(), binary, "database-rights")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}
	if os.Getenv("CI") != "" {
		if _, err := exec.LookPath("docker"); err != nil {
			t.Fatalf("offline CI catalog proof requires the container runtime: %v", err)
		}
		cmd = exec.CommandContext(t.Context(), "docker", "run", "--rm", "--network", "none", "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--cpus", "1", "--memory", "256m", "--mount", "type=bind,source="+filepath.Dir(binary)+",target=/command,readonly", "--entrypoint", "/command/"+filepath.Base(binary), "ghcr.io/cybermonklabs/legion/ci@sha256:d66b366dac61b575bee2aef07e9c26e8070096fbe84a3d4d3eb0da069b5d76db", "database-rights")
	}
	actual, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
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
	embedded, err := migrationFiles.ReadFile("migrations/" + DatabaseRightsMigration)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(migration, embedded) {
		t.Fatal("regenerate the rights migration from its internal policy")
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
		tx, err := fixture.admin.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.Background())
		if _, err := tx.Exec(t.Context(), `alter schema public rename to broker_test; set local role cipher_migrate; set local search_path=broker_test`); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), string(migration)); err != nil {
			t.Fatal(err)
		}
		if err := CheckDatabaseRights(t.Context(), tx, "broker_test"); err != nil {
			t.Fatal(err)
		}
		if err := CheckDatabaseRights(t.Context(), tx, "unrecognized_fixture_schema"); err == nil {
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
	raw := os.Getenv("BROKER_TEST_DATABASE_URL")
	if raw == "" {
		t.Fatal("BROKER_TEST_DATABASE_URL must name isolated disposable PostgreSQL for the rights proof")
	}
	control, err := pgx.Connect(t.Context(), raw)
	if err != nil {
		t.Fatal(err)
	}
	defer control.Close(context.Background())
	suffix := strings.ReplaceAll(uuid.NewString(), "-", "")
	f := databaseRightsFixture{old: "rights_old_" + suffix, migrate: "rights_migrate_" + suffix, serving: "rights_serving_" + suffix}
	roles := []string{f.old, f.migrate, f.serving}
	for _, role := range roles {
		if _, err := control.Exec(t.Context(), "create role "+pgx.Identifier{role}.Sanitize()+" login password '"+suffix+"'"); err != nil {
			t.Fatal(err)
		}
	}
	// Register before DatabaseOn so the database and its ACL dependencies go first.
	t.Cleanup(func() {
		conn, err := pgx.Connect(context.Background(), raw)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close(context.Background())
		for _, role := range roles {
			if _, err := conn.Exec(context.Background(), "drop role "+pgx.Identifier{role}.Sanitize()); err != nil {
				t.Error(err)
			}
		}
	})
	f.dsn = testdb.DatabaseOn(t, raw, "", "cipher_roles_fixture")
	for role, dest := range map[string]*string{f.migrate: &f.migrationDSN, f.serving: &f.servingDSN, f.old: &f.oldDSN} {
		parsed, err := url.Parse(f.dsn)
		if err != nil {
			t.Fatal(err)
		}
		parsed.User = url.UserPassword(role, suffix)
		*dest = parsed.String()
	}
	f.admin, err = pgx.Connect(t.Context(), f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.admin.Close(context.Background()) })
	historical := fstest.MapFS{}
	files, err := migrationFiles.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if file.IsDir() || file.Name() == DatabaseRightsMigration {
			continue
		}
		data, err := migrationFiles.ReadFile("migrations/" + file.Name())
		if err != nil {
			t.Fatal(err)
		}
		historical["migrations/"+file.Name()] = &fstest.MapFile{Data: data}
	}
	previous, err := Open(t.Context(), f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	err = previous.migrateAll(t.Context(), historical)
	previous.Close()
	if err != nil {
		t.Fatalf("migrate the compatible source schema: %v", err)
	}
	inventory, err := DatabaseRightsJSON()
	if err != nil {
		t.Fatal(err)
	}
	if out, err := f.prepare(t, inventory).CombinedOutput(); err != nil {
		t.Fatalf("prepare fixture: %v\n%s", err, out)
	}
	if err := CheckDatabaseRights(t.Context(), f.admin, "public"); err != nil {
		t.Fatalf("preparation reader catalog: %v", err)
	}
	// Prove authentication/CONNECT as the NOINHERIT migration LOGIN, not an
	// administrator session with a later role switch.
	st, err := OpenPreparedMigrations(t.Context(), f.migrationDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.MigrateAll(t.Context()); err != nil {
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
