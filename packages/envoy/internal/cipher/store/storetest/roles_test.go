package storetest

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/testpg/pgcluster"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

const fixedRolesChildURL = "STORETEST_FIXED_ROLES_CHILD_URL"
const fixedRolesChildResult = "storetest fixed roles: "

func TestFixedRolesBootstrapAcrossProcesses(t *testing.T) {
	// The exact test selector means a copy without TestMain still runs only this
	// marked branch, never the parent which starts two more copies.
	if raw := os.Getenv(fixedRolesChildURL); raw != "" {
		name, err := makeTemplate(raw)
		if err != nil {
			t.Fatal(err)
		}
		admin, err := connectFixtureAdmin(t.Context(), raw)
		if err != nil {
			t.Fatal(err)
		}
		defer admin.Close(context.Background())
		fmt.Println(fixedRolesChildResult + name + " " + fixedRoleSnapshot(t, admin))
		return
	}
	t.Parallel()
	t.Run("shared server", func(t *testing.T) {
		concurrentRoleBootstraps(t, serverURL(t))
	})
	t.Run("fresh isolated server", func(t *testing.T) {
		server := requiredRoleServer(t)
		concurrentRoleBootstraps(t, server.String())
	})

	// All mutations are cluster-wide, so even the warm-template refusal rows
	// get isolated clusters rather than other databases on the shared server.
	for _, role := range []string{"cipher_migrate", "cipher_serving"} {
		t.Run(role+" refuses unsafe existing roles", func(t *testing.T) {
			server := requiredRoleServer(t)
			if _, err := makeTemplate(server.String()); err != nil {
				t.Fatal(err)
			}
			admin, err := pgx.Connect(t.Context(), server.String())
			if err != nil {
				t.Fatal(err)
			}
			defer admin.Close(context.Background())
			for _, defect := range []string{"LOGIN", "SUPERUSER", "CREATEDB", "CREATEROLE", "REPLICATION", "BYPASSRLS", "membership"} {
				t.Run(defect, func(t *testing.T) {
					alter, restore := "alter role "+pgx.Identifier{role}.Sanitize()+" "+defect,
						"alter role "+pgx.Identifier{role}.Sanitize()+" no"+defect
					if defect == "membership" {
						execRoleFixture(t, admin, "create role unsafe_parent nologin")
						alter = "grant unsafe_parent to " + pgx.Identifier{role}.Sanitize()
						restore = "revoke unsafe_parent from " + pgx.Identifier{role}.Sanitize() + "; drop role unsafe_parent"
					}
					execRoleFixture(t, admin, alter)
					defer execRoleFixture(t, admin, restore)
					before := fixedRoleSnapshot(t, admin)
					_, err := makeTemplate(server.String())
					if err == nil || !strings.Contains(err.Error(), role) || !strings.Contains(err.Error(), defect) {
						t.Fatalf("bootstrap with %s %s = %v; want the role and defect named", role, defect, err)
					}
					if after := fixedRoleSnapshot(t, admin); after != before {
						t.Fatalf("bootstrap repaired an unsafe existing role: before %s; after %s", before, after)
					}
				})
			}
		})
	}
}

func concurrentRoleBootstraps(t *testing.T, raw string) {
	t.Helper()
	if os.Getenv(fixedRolesChildURL) != "" {
		t.Fatal("a fixed-role bootstrap child cannot start another copy of itself")
	}
	admin, err := connectFixtureAdmin(t.Context(), controlURL(t, raw))
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(context.Background())
	release, err := takeTemplateLock(admin)
	if err != nil {
		t.Fatal(err)
	}
	server, err := url.Parse(raw)
	if err != nil {
		t.Fatal("the bootstrap server URL does not parse")
	}
	var applications []string
	type child struct {
		output bytes.Buffer
		done   chan struct{}
		err    error
	}
	children := make([]child, 2)
	for i := range children {
		child := &children[i]
		app, err := testdb.NewDatabaseName("broker_roles_child")
		if err != nil {
			t.Fatal(err)
		}
		applications = append(applications, app)
		childURL := testdb.DatabaseURL(*server, strings.TrimPrefix(server.Path, "/"), "application_name="+app)
		ctx, cancel := context.WithCancel(testwait.Context(t))
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestFixedRolesBootstrapAcrossProcesses$", "-test.timeout=0")
		cmd.Env = append(os.Environ(), fixedRolesChildURL+"="+childURL)
		cmd.Stdout, cmd.Stderr = &child.output, &child.output
		if err := cmd.Start(); err != nil {
			cancel()
			t.Fatalf("start fixed-role bootstrap child: %v", err)
		}
		child.done = make(chan struct{})
		go func() {
			child.err = cmd.Wait()
			close(child.done)
		}()
		t.Cleanup(func() {
			cancel()
			testwait.Receive(t, "the fixed-role bootstrap child to exit", child.done)
		})
	}
	testwait.Until(t, "both bootstrap binaries to wait on the server-wide template lock", func() (int, bool) {
		for i := range children {
			select {
			case <-children[i].done:
				t.Fatalf("bootstrap child %d returned before the lock was released: %v\n%s", i, children[i].err, &children[i].output)
			default:
			}
		}
		var waiting int
		if err := admin.QueryRow(t.Context(), `select count(*) from pg_stat_activity
			where application_name=any($1) and $2=any(pg_blocking_pids(pid))`,
			applications, int32(admin.PgConn().PID())).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting, waiting == len(children)
	})
	if err := release(t.Context()); err != nil {
		t.Fatal(err)
	}
	var results []string
	for i := range children {
		child := &children[i]
		testwait.Receive(t, "both fixed-role bootstrap processes to finish", child.done)
		if child.err != nil {
			t.Errorf("bootstrap child %d: %v\n%s", i, child.err, &child.output)
			continue
		}
		var result string
		for _, line := range strings.Split(child.output.String(), "\n") {
			if strings.HasPrefix(line, fixedRolesChildResult) {
				result = strings.TrimPrefix(line, fixedRolesChildResult)
			}
		}
		if result == "" {
			t.Errorf("bootstrap child %d reported no fixed-role snapshot:\n%s", i, &child.output)
		}
		results = append(results, result)
	}
	if len(results) == 2 && results[0] != results[1] {
		t.Errorf("parallel bootstrap processes disagree: %s; %s", results[0], results[1])
	}
	var safe int
	if err := admin.QueryRow(t.Context(), `select count(*) from pg_roles r
		where rolname in ('cipher_migrate','cipher_serving')
		and not (rolcanlogin or rolsuper or rolcreatedb or rolcreaterole or rolreplication or rolbypassrls)
		and not exists(select from pg_auth_members where member=r.oid)`).Scan(&safe); err != nil {
		t.Fatal(err)
	}
	if safe != 2 {
		t.Fatalf("parallel bootstrap left %d safe NOLOGIN roles, want both: %s", safe, fixedRoleSnapshot(t, admin))
	}
}

func fixedRoleSnapshot(t *testing.T, admin *pgx.Conn) string {
	t.Helper()
	var snapshot string
	if err := admin.QueryRow(t.Context(), `select coalesce(jsonb_agg(jsonb_build_object(
		'oid', r.oid, 'name', rolname, 'login', rolcanlogin, 'superuser', rolsuper,
		'createdb', rolcreatedb, 'createrole', rolcreaterole, 'replication', rolreplication,
		'bypassrls', rolbypassrls, 'memberships', (select coalesce(jsonb_agg(jsonb_build_object(
			'role', roleid, 'inherit', inherit_option, 'set', set_option, 'admin', admin_option)
			order by roleid), '[]'::jsonb) from pg_catalog.pg_auth_members where member=r.oid))
		order by rolname), '[]'::jsonb)::text from pg_catalog.pg_roles r
		where rolname in ('cipher_migrate','cipher_serving')`).Scan(&snapshot); err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func execRoleFixture(t *testing.T, admin *pgx.Conn, statement string) {
	t.Helper()
	if _, err := admin.Exec(context.Background(), statement); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func TestFixtureCapabilitiesKeepServingRestricted(t *testing.T) {
	t.Parallel()
	for _, empty := range []bool{false, true} {
		t.Run(fmt.Sprintf("empty=%t", empty), func(t *testing.T) {
			params := []string{"pool_max_conns=2", "application_name=storetest%20serving", "options=-c%20statement_timeout%3D10000"}
			var fixture Fixture
			if empty {
				fixture = Empty(t, params...)
			} else {
				serving := URL(t, params...)
				fixture = Fixture{ServingURL: serving, AdminURL: AdminURL(t, serving), MigrationURL: MigrationURL(t, serving)}
			}
			admin, err := connectFixtureAdmin(t.Context(), fixture.AdminURL)
			if err != nil {
				t.Fatal(err)
			}
			defer admin.Close(context.Background())
			var versionTable *string
			if err := admin.QueryRow(t.Context(), "select to_regclass('broker_schema_migrations')::text").Scan(&versionTable); err != nil {
				t.Fatal(err)
			}
			if (versionTable == nil) != empty {
				t.Fatalf("empty=%t resolves migration versions as %v", empty, versionTable)
			}
			migration, err := store.OpenPreparedMigrations(t.Context(), fixture.MigrationURL)
			if err != nil {
				t.Fatal(err)
			}
			if err := migration.MigrateAll(t.Context()); err != nil {
				migration.Close()
				t.Fatal(err)
			}
			migration.Close()
			serving, err := store.Open(t.Context(), fixture.ServingURL)
			if err != nil {
				t.Fatal(err)
			}
			defer serving.Close()
			if err := serving.CheckServingAuthority(t.Context()); err != nil {
				t.Fatal(err)
			}
			var database, login, selected, schema, app, timeout string
			var memberships []string
			if err := serving.Pool.QueryRow(t.Context(), `select current_database(), session_user::text, current_user::text,
				current_schema(), current_setting('application_name'), current_setting('statement_timeout'),
				array(select pg_get_userbyid(roleid) from pg_auth_members where member=(select oid from pg_roles where rolname=session_user) order by roleid)`).
				Scan(&database, &login, &selected, &schema, &app, &timeout, &memberships); err != nil {
				t.Fatal(err)
			}
			if login != selected || schema != testSchema || app != "storetest serving" || timeout != "10s" || !slices.Equal(memberships, []string{"cipher_serving"}) {
				t.Fatalf("serving identity/schema/settings: login=%s current=%s schema=%s app=%q timeout=%s memberships=%v", login, selected, schema, app, timeout, memberships)
			}
			servingKey := fixtureKey(t, fixture.ServingURL)
			for _, raw := range []string{fixture.AdminURL, fixture.MigrationURL} {
				if got := fixtureKey(t, raw); got != servingKey {
					t.Fatalf("fixture capabilities identify different databases: %s", got)
				}
			}
			for _, raw := range []string{fixture.AdminURL, fixture.MigrationURL, fixture.ServingURL} {
				parsed, err := url.Parse(raw)
				if err != nil || !strings.Contains(parsed.RawQuery, params[2]) {
					t.Fatal("a fixture capability changed an unrelated raw query pair")
				}
			}
			if serving.Pool.Config().MaxConns != 2 {
				t.Fatalf("serving pool has %d connections, want 2", serving.Pool.Config().MaxConns)
			}
			if _, err := serving.Pool.Exec(t.Context(), "create table forbidden_serving_ddl (id integer)"); sqlState(err) != "42501" {
				t.Fatalf("serving CREATE = %v; want SQLSTATE 42501", err)
			}
			if _, err := AdminPool(t, serving.Pool).Exec(t.Context(), "create table explicit_administrator_ddl (id integer)"); err != nil {
				t.Fatalf("explicit administrator CREATE: %v", err)
			}
			if err := store.CheckDatabaseRights(t.Context(), admin, testSchema); err == nil {
				t.Fatal("control: the complete object census accepted an extra administrator-owned table")
			}
			if _, err := admin.Exec(t.Context(), "drop table explicit_administrator_ddl"); err != nil {
				t.Fatal(err)
			}
			if err := store.CheckDatabaseRights(t.Context(), admin, testSchema); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestFixtureLoginsAuthenticateWithTheirOwnPasswords(t *testing.T) {
	t.Parallel()
	server := requiredRoleServer(t)
	if _, err := makeTemplate(server.String()); err != nil {
		t.Fatal(err)
	}
	adminURL := testdb.DatabaseOn(t, server.String(), "", "broker_authentication", "search_path="+testSchema)
	fixture := prepareFixture(t, adminURL, true)
	for _, raw := range []string{fixture.MigrationURL, fixture.ServingURL} {
		config, err := pgx.ParseConfig(raw)
		if err != nil {
			t.Fatal("fixture LOGIN URL does not parse")
		}
		conn, err := pgx.ConnectConfig(t.Context(), config.Copy())
		if err != nil {
			t.Fatalf("authenticate with the fixture LOGIN's own password: %v", err)
		}
		var actual string
		if err := conn.QueryRow(t.Context(), "select session_user::text").Scan(&actual); err != nil || actual != config.User {
			t.Fatalf("authenticated session user = %s, %v; want the fixture LOGIN", actual, err)
		}
		conn.Close(context.Background())
		for _, password := range []string{"", rand.Text()} {
			wrong := config.Copy()
			wrong.Password = password
			conn, err := pgx.ConnectConfig(t.Context(), wrong)
			if conn != nil {
				conn.Close(context.Background())
			}
			if sqlState(err) != "28P01" {
				t.Fatalf("authentication without the fixture LOGIN's own password = %v; want SQLSTATE 28P01", err)
			}
		}
	}
}

func requiredRoleServer(t *testing.T) url.URL {
	t.Helper()
	server := pgcluster.Start(t, true)
	admin, err := pgx.Connect(t.Context(), server.String())
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(context.Background())
	var version int
	if err := admin.QueryRow(t.Context(), "select current_setting('server_version_num')::integer").Scan(&version); err != nil || version/10000 != 18 {
		t.Fatalf("required isolated PostgreSQL 18 fixture: version=%d error=%v", version, err)
	}
	return server
}

func sqlState(err error) string {
	var postgres *pgconn.PgError
	if errors.As(err, &postgres) {
		return postgres.Code
	}
	return ""
}
