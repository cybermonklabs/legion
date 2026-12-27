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

func testNames(t *testing.T, conn *pgx.Conn) (user, database, stranger string) {
	t.Helper()
	random := make([]byte, 4)
	_, _ = rand.Read(random)
	suffix := "_" + hex.EncodeToString(random)
	user, database, stranger = "broker"+suffix, "broker"+suffix, "stranger"+suffix
	t.Cleanup(func() {
		ctx := context.Background()
		_, _ = conn.Exec(ctx, "DROP DATABASE IF EXISTS "+ident(database)+" WITH (FORCE)")
		for _, role := range []string{user, stranger} {
			_, _ = conn.Exec(ctx, "DROP ROLE IF EXISTS "+ident(role))
		}
	})
	return user, database, stranger
}

func brokerPassword(t *testing.T, d initDirs) string {
	t.Helper()
	password, err := readPassword(filepath.Join(d.broker, "pgpass"))
	if err != nil {
		t.Fatal(err)
	}
	return password
}

func TestTheDatabaseJobGivesTheBrokerItsDatabaseAloneAndItsPassword(t *testing.T) {
	conn := superuserConn(t)
	user, database, stranger := testNames(t, conn)
	ctx := context.Background()
	d := newInitDirs(t)
	runInit(t, d.args())
	password := brokerPassword(t, d)
	var log bytes.Buffer
	if err := apply(ctx, conn, user, database, password, &log); err != nil {
		t.Fatalf("the database job: %v", err)
	}
	if _, err := conn.Exec(ctx, "CREATE ROLE "+ident(stranger)+" LOGIN"); err != nil {
		t.Fatal(err)
	}

	check := func() {
		t.Helper()
		for _, want := range []struct {
			role, privilege string
			held            bool
		}{{user, "CONNECT", true}, {stranger, "CONNECT", false}, {stranger, "TEMPORARY", false}} {
			var held bool
			if err := conn.QueryRow(ctx, "SELECT has_database_privilege($1, $2, $3)", want.role, database, want.privilege).Scan(&held); err != nil {
				t.Fatal(err)
			}
			if held != want.held {
				t.Errorf("%s holds %s on %s: %v, want %v", want.role, want.privilege, database, held, want.held)
			}
		}
		var owner, stored string
		if err := conn.QueryRow(ctx, "SELECT pg_get_userbyid(datdba) FROM pg_database WHERE datname = $1", database).Scan(&owner); err != nil || owner != user {
			t.Fatalf("%s is owned by %q (%v), want %s, which makes the auth service's tables", database, owner, err, user)
		}
		if err := conn.QueryRow(ctx, "SELECT rolpassword FROM pg_authid WHERE rolname = $1", user).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		if want, _ := scramVerifier(password, derivedSalt(password)); stored != want {
			t.Errorf("%s's stored verifier is not its password file's", user)
		}
	}
	check()

	before := password
	if err := os.WriteFile(filepath.Join(d.broker, "pgpass"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	runInit(t, d.args())
	password = brokerPassword(t, d)
	if password == before {
		t.Fatal("init did not write the broker's emptied password file again")
	}
	if err := apply(ctx, conn, user, database, password, &log); err != nil {
		t.Fatalf("the database job's second run: %v", err)
	}
	check()
}
