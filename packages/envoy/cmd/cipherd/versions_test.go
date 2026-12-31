package main

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestTheBinaryVersionsJudgesTheRecordedMigrationsAndWritesNothing(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	binary := buildBroker(t)

	unmigrated := storetest.DatabaseURL(t)
	out := runBrokerCommand(t, binary, unmigrated, "http://127.0.0.1:9", 1, versionsCommand)
	if !strings.Contains(out, "versions: NOTHING CHECKED: broker_schema_migrations records no version") {
		t.Errorf("an unmigrated database does not read as nothing checked:\n%s", out)
	}
	st, err := store.Open(ctx, unmigrated)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var tables int
	if err := st.Pool.QueryRow(ctx, `select count(*) from information_schema.tables where table_schema = 'public'`).Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if tables != 0 {
		t.Errorf("the subcommand left %d tables behind, want a database it never migrated", tables)
	}

	migrated := storetest.URL(t)
	m, err := store.Open(ctx, migrated)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	out = runBrokerCommand(t, binary, migrated, "http://127.0.0.1:9", 0, versionsCommand)
	if !strings.HasSuffix(strings.TrimSpace(out), "versions: ok") {
		t.Errorf("control, a database with the expected migrations, does not read ok:\n%s", out)
	}

	var own string
	if err := m.Pool.QueryRow(ctx, "select name from broker_schema_migrations where version = 1").Scan(&own); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Pool.Exec(ctx, "update broker_schema_migrations set name = '0001_another_branch.up.sql' where version = 1"); err != nil {
		t.Fatalf("record another file under version 1: %v", err)
	}
	out = runBrokerCommand(t, binary, migrated, "http://127.0.0.1:9", 1, versionsCommand)
	if !strings.Contains(out, "versions: REFUSED version 1 is recorded as 0001_another_branch.up.sql") {
		t.Errorf("a row recording another file is not refused:\n%s", out)
	}
	var name string
	if err := m.Pool.QueryRow(ctx, "select name from broker_schema_migrations where version = 1").Scan(&name); err != nil {
		t.Fatal(err)
	}
	if name != "0001_another_branch.up.sql" {
		t.Errorf("the check changed the row it refused to %q; it must write nothing", name)
	}

	if _, err := m.Pool.Exec(ctx, `update broker_schema_migrations set name = $1 where version = 1`, own); err != nil {
		t.Fatalf("record this build's file under version 1 again: %v", err)
	}
	if _, err := m.Pool.Exec(ctx, "update nats_login_schema_migrations set name = '0001_another_branch.up.sql' where version = 1"); err != nil {
		t.Fatalf("record another file under version 1 of the login's list: %v", err)
	}
	out = runBrokerCommand(t, binary, migrated, "http://127.0.0.1:9", 1, versionsCommand)
	if !strings.Contains(out, "versions: REFUSED version 1 is recorded as 0001_another_branch.up.sql") || !strings.HasSuffix(strings.TrimSpace(out), "versions: NOT OK") {
		t.Errorf("a row of the login's list recording another file is not refused:\n%s", out)
	}
	if _, err := m.Pool.Exec(ctx, "drop table nats_login_schema_migrations"); err != nil {
		t.Fatalf("drop the login's list: %v", err)
	}
	out = runBrokerCommand(t, binary, migrated, "http://127.0.0.1:9", 0, versionsCommand)
	if !strings.Contains(out, "versions: nats_login_schema_migrations records no version") {
		t.Errorf("a database from before the login's list does not read ok:\n%s", out)
	}

	out = runBrokerCommand(t, binary, migrated, "http://127.0.0.1:9", 2, versionsCommand, "extra")
	if !strings.Contains(out, "usage: broker versions, with no argument") {
		t.Errorf("an argument is not refused with the usage line:\n%s", out)
	}
}
