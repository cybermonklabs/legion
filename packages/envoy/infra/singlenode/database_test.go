package singlenode

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/jackc/pgx/v5"
)

func superuserConn(t *testing.T) *pgx.Conn {
	t.Helper()
	dsn := os.Getenv("LEGION_TEST_PG_DSN")
	if dsn == "" {
		if os.Getenv("TEST_SRCDIR") != "" || os.Getenv("GITHUB_ACTIONS") == "true" {
			t.Fatal("LEGION_TEST_PG_DSN is unset")
		}
		t.Skip("LEGION_TEST_PG_DSN is unset")
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect to LEGION_TEST_PG_DSN: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	var super bool
	if err := conn.QueryRow(ctx, "SELECT rolsuper FROM pg_roles WHERE rolname = current_user").Scan(&super); err != nil {
		t.Fatal(err)
	}
	if !super {
		t.Skip("the database job makes databases owned by other roles and reads their verifiers, which takes a superuser login, and LEGION_TEST_PG_DSN's is none")
	}
	return conn
}

func testNames(t *testing.T, conn *pgx.Conn) names {
	t.Helper()
	random := make([]byte, 4)
	_, _ = rand.Read(random)
	suffix := "_" + hex.EncodeToString(random)
	n := names{
		broker: "broker" + suffix, provision: "role_generation" + suffix, roleService: "role_service" + suffix,
		writer: "role_generation_writer" + suffix, brokerDatabase: "broker" + suffix, authorityDatabase: "role_generation" + suffix,
	}
	t.Cleanup(func() {
		ctx := context.Background()
		for _, database := range []string{n.brokerDatabase, n.authorityDatabase} {
			_, _ = conn.Exec(ctx, "DROP DATABASE IF EXISTS "+ident(database)+" WITH (FORCE)")
		}
		for _, role := range []string{n.roleService, n.provision, n.broker, n.writer, "stranger" + suffix} {
			_, _ = conn.Exec(ctx, "DROP ROLE IF EXISTS "+ident(role))
		}
	})
	return n
}

func passwordsOf(t *testing.T, dirs initDirs) map[string]string {
	t.Helper()
	passwords := map[string]string{}
	for _, u := range databaseUsers(dirs.broker, dirs.provision, dirs.roleService) {
		password, err := readPassword(filepath.Join(u.dir, "pgpass"), u.database, u.user)
		if err != nil {
			t.Fatal(err)
		}
		passwords[u.user] = password
	}
	return passwords
}

func TestTheDatabaseJobGivesEachUserItsDatabaseAloneAndItsPassword(t *testing.T) {
	conn := superuserConn(t)
	n := testNames(t, conn)
	ctx := context.Background()
	d := newInitDirs(t)
	runInit(t, d.args())
	passwords := passwordsOf(t, d)
	var log bytes.Buffer
	if err := apply(ctx, conn, n, passwords, &log); err != nil {
		t.Fatalf("the database job: %v", err)
	}
	if _, err := conn.Exec(ctx, "CREATE ROLE "+ident("stranger"+n.broker[len("broker"):])+" LOGIN"); err != nil {
		t.Fatal(err)
	}
	stranger := "stranger" + n.broker[len("broker"):]

	privilege := func(role, database, what string) bool {
		t.Helper()
		var held bool
		if err := conn.QueryRow(ctx, "SELECT has_database_privilege($1, $2, $3)", role, database, what).Scan(&held); err != nil {
			t.Fatal(err)
		}
		return held
	}
	for _, want := range []struct {
		role, database string
		connect        bool
	}{
		{n.broker, n.brokerDatabase, true},
		{n.broker, n.authorityDatabase, false},
		{n.provision, n.authorityDatabase, true},
		{n.provision, n.brokerDatabase, false},
		{n.roleService, n.authorityDatabase, true},
		{n.roleService, n.brokerDatabase, false},
		{stranger, n.brokerDatabase, false},
		{stranger, n.authorityDatabase, false},
	} {
		if got := privilege(want.role, want.database, "CONNECT"); got != want.connect {
			t.Errorf("%s may connect to %s: %v, want %v", want.role, want.database, got, want.connect)
		}
	}
	for _, database := range []string{n.brokerDatabase, n.authorityDatabase} {
		if privilege(stranger, database, "TEMPORARY") {
			t.Errorf("a role the job did not name may make temporary tables in %s: TEMPORARY is still PUBLIC's", database)
		}
	}

	var owner string
	if err := conn.QueryRow(ctx, "SELECT pg_get_userbyid(datdba) FROM pg_database WHERE datname = $1", n.authorityDatabase).Scan(&owner); err != nil || owner != n.provision {
		t.Fatalf("%s is owned by %q (%v), want %s, which makes the authority's tables", n.authorityDatabase, owner, err, n.provision)
	}
	var member, brokerMember, writerLogs bool
	if err := conn.QueryRow(ctx, "SELECT pg_has_role($1, $2, 'MEMBER'), pg_has_role($3, $2, 'MEMBER'), (SELECT rolcanlogin FROM pg_roles WHERE rolname = $2)",
		n.roleService, n.writer, n.broker).Scan(&member, &brokerMember, &writerLogs); err != nil {
		t.Fatal(err)
	}
	if !member || brokerMember || writerLogs {
		t.Fatalf("%s is a member of %s: %v; %s: %v; %s logs in: %v; want the role service alone a member of a role that does not log in",
			n.roleService, n.writer, member, n.broker, brokerMember, n.writer, writerLogs)
	}
	var settings []string
	if err := conn.QueryRow(ctx, "SELECT setconfig FROM pg_db_role_setting s JOIN pg_database d ON d.oid = s.setdatabase WHERE d.datname = $1 AND s.setrole = 0",
		n.authorityDatabase).Scan(&settings); err != nil || len(settings) != 1 || settings[0] != "synchronous_commit=on" {
		t.Fatalf("%s's settings are %v (%v), want synchronous_commit=on", n.authorityDatabase, settings, err)
	}

	verifier := func(role string) string {
		t.Helper()
		var stored string
		if err := conn.QueryRow(ctx, "SELECT rolpassword FROM pg_authid WHERE rolname = $1", role).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		return stored
	}
	for role, password := range map[string]string{n.broker: passwords[brokerUser], n.provision: passwords[provisionUser], n.roleService: passwords[roleServiceUser]} {
		if want, _ := scramVerifier(password, derivedSalt(password)); verifier(role) != want {
			t.Errorf("%s's stored verifier is not its password file's", role)
		}
	}

	if err := os.WriteFile(filepath.Join(d.broker, "pgpass"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	runInit(t, d.args())
	changed := passwordsOf(t, d)
	if changed[brokerUser] == passwords[brokerUser] {
		t.Fatal("init did not write the broker's emptied password file again")
	}
	if err := apply(ctx, conn, n, changed, &log); err != nil {
		t.Fatalf("the database job's second run: %v", err)
	}
	if want, _ := scramVerifier(changed[brokerUser], derivedSalt(changed[brokerUser])); verifier(n.broker) != want {
		t.Fatal("the second run did not set the broker's new password from its file")
	}
	if !privilege(n.broker, n.brokerDatabase, "CONNECT") || privilege(stranger, n.authorityDatabase, "CONNECT") {
		t.Fatal("the second run changed who may connect")
	}
}
