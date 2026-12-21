package storetest

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestATemplateServerURLThatDoesNotParseIsNeverPrinted(t *testing.T) {
	t.Parallel()
	const planted = "plantedfirstpart"
	raw := "postgres://u:" + planted + "#rest@db.example:5432/postgres"
	if _, err := url.Parse(raw); err == nil || !strings.Contains(errors.Unwrap(err).Error(), planted) {
		t.Fatalf("control: url.Parse of the planted URL answers %v; want an error whose wrapped error quotes the password's first part, or this test proves nothing", err)
	}
	_, err := makeTemplate(raw)
	if err == nil {
		t.Fatal("makeTemplate of a URL that does not parse answered no error")
	}
	for _, part := range []string{planted, "rest", "db.example"} {
		if strings.Contains(err.Error(), part) {
			t.Errorf("makeTemplate's error %q prints %q of the URL it could not parse; want no part of it", err, part)
		}
	}
}

func TestEachURLIsAMigratedDatabaseOfItsOwn(t *testing.T) {
	ctx := context.Background()
	want := embeddedMigrations(t)
	connect := func(t *testing.T, dsn string) *pgx.Conn {
		t.Helper()
		conn, err := pgx.Connect(ctx, dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close(ctx) })
		return conn
	}
	var first string
	t.Run("first", func(t *testing.T) {
		dsn := URL(t)
		conn := connect(t, dsn)
		var recorded int
		if err := conn.QueryRow(ctx, "select count(*) from broker_schema_migrations").Scan(&recorded); err != nil {
			t.Fatalf("read the copy's applied migrations: %v", err)
		}
		if recorded != want {
			t.Fatalf("the copy records %d migrations, want the %d the store embeds", recorded, want)
		}
		if err := conn.QueryRow(ctx, "select current_database()").Scan(&first); err != nil {
			t.Fatal(err)
		}
		if _, err := connect(t, AdminURL(t, dsn)).Exec(ctx, "create table storetest_probe (x int)"); err != nil {
			t.Fatal(err)
		}
		other := connect(t, URL(t))
		var database string
		var probe *string
		if err := other.QueryRow(ctx, "select current_database(), to_regclass('storetest_probe')::text").Scan(&database, &probe); err != nil {
			t.Fatal(err)
		}
		if database == first || probe != nil {
			t.Fatalf("a second URL of the same test is database %s and sees storetest_probe as %v; want a database other than %s, without it", database, probe, first)
		}
	})
	// pg_database is the server's, the same from any of its databases, so it is read in an empty
	// database of this test's own, never in the one the server's URL names.
	admin := connect(t, adminPool(t).DatabaseOn(t, "", "broker_url_test"))
	var left bool
	if err := admin.QueryRow(ctx, "select exists (select from pg_database where datname = $1)", first).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left {
		t.Fatalf("database %s is still on the server after its test ended", first)
	}
}
