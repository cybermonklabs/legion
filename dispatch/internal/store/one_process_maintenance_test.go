package store

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/internal/testkit/testpg/testdb"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

const maintenanceWorkersQuery = `select setting, source from pg_settings where name = 'max_parallel_maintenance_workers'`

// The migrations give the database, not a role, max_parallel_maintenance_workers = 0, so each
// session of every login there starts with it, and a session may set another value. A login that
// holds no membership reads 0 from the database's settings (pg_settings.source "database") in a new
// session. Roles span the cluster, so the login takes a random name and is dropped with the test's
// database when the test ends (dropRoleAfterTestDatabase). A server whose login cannot create a
// role skips the test outside CI, saying so.
//
// Control: before the migrations the login's session reads the setting from another source, and the
// test fails at that point if it reads it from the database.
func TestEveryLoginStartsWithOneProcessForMaintenance(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openEmptyTestStore(t)
	database := s.Pool.Config().ConnConfig.Database
	suffix := randomDatabaseSuffix(t)
	reader := "maintenance_reader_" + suffix
	password := randomDatabaseSuffix(t)
	if _, err := s.Pool.Exec(ctx, "create role "+reader+" login nosuperuser nocreaterole password '"+password+"'"); err != nil {
		if ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
			testdb.SkipOutsideCI(t, "the test server's login cannot create the login that reads the setting (it needs CREATEROLE or superuser): %v", err)
		}
		t.Fatalf("create the login that reads the setting: %v", err)
	}
	t.Cleanup(func() {
		testwait.Until(t, "the login's sessions to end", func() (struct{}, bool) {
			var sessions int
			if err := s.Pool.QueryRow(context.Background(), "select count(*) from pg_stat_activity where usename = $1", reader).Scan(&sessions); err != nil {
				t.Fatalf("count the login's sessions: %v", err)
			}
			return struct{}{}, sessions == 0
		})
		dropRoleAfterTestDatabase(t, s, reader)
	})
	if _, err := s.Pool.Exec(ctx, "grant connect on database "+database+" to "+reader); err != nil {
		t.Fatalf("let the login connect: %v", err)
	}
	config, err := pgx.ParseConfig(s.Pool.Config().ConnString())
	if err != nil {
		t.Fatalf("parse the database's URL: %v", err)
	}
	connect := func(what string) *pgx.Conn {
		t.Helper()
		as := config.Copy()
		as.User, as.Password, as.Database = reader, password, database
		conn, err := pgx.ConnectConfig(ctx, as)
		if err != nil {
			t.Fatalf("connect as %s to %s for %s: %v", reader, database, what, err)
		}
		t.Cleanup(func() { _ = conn.Close(context.Background()) })
		return conn
	}
	workers := func(conn *pgx.Conn, what string) (setting, source string) {
		t.Helper()
		if err := conn.QueryRow(ctx, maintenanceWorkersQuery).Scan(&setting, &source); err != nil {
			t.Fatalf("%s: read max_parallel_maintenance_workers: %v", what, err)
		}
		return setting, source
	}

	if setting, source := workers(connect("the control"), "control: a session of the login before the migrations"); source == "database" {
		t.Fatalf("control: before the migrations a session of the login reads max_parallel_maintenance_workers %s from the database's settings, want another source", setting)
	}
	if err := s.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	var settings []string
	if err := s.Pool.QueryRow(ctx, `select coalesce((select setconfig from pg_db_role_setting
		where setrole = 0 and setdatabase = (select oid from pg_database where datname = current_database())), '{}')`).Scan(&settings); err != nil {
		t.Fatalf("read the database's settings: %v", err)
	}
	if !slices.Contains(settings, "max_parallel_maintenance_workers=0") {
		t.Errorf("pg_db_role_setting holds %q for every role in this database, want max_parallel_maintenance_workers=0 among them", settings)
	}
	after := connect("the reading after the migrations")
	if setting, source := workers(after, "a new session of the login"); setting != "0" || source != "database" {
		t.Errorf("a new session of the login reads max_parallel_maintenance_workers %s from %q, want 0 from \"database\"", setting, source)
	}
	if _, err := after.Exec(ctx, "set max_parallel_maintenance_workers = 2"); err != nil {
		t.Fatalf("set the session's own max_parallel_maintenance_workers: %v", err)
	}
	if setting, source := workers(after, "the session after its own set"); setting != "2" || source != "session" {
		t.Errorf("after its own set the session reads max_parallel_maintenance_workers %s from %q, want 2 from \"session\"", setting, source)
	}
}
