package main

import (
	"bytes"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheBinaryVersionsJudgesTheRecordedMigrationsAndWritesNothing(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	settings := append(productionEnv(t, nil),
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:9",
	)
	env := make(map[string]string, len(settings)+1)
	for _, setting := range settings {
		name, value, _ := strings.Cut(setting, "=")
		env[name] = value
	}
	check := func(databaseURL string, wantExit int) string {
		t.Helper()
		env["BROKER_DATABASE_URL"] = databaseURL
		var stdout, stderr bytes.Buffer
		got := versions(ctx, func(name string) string { return env[name] }, &stdout, &stderr)
		if got != wantExit {
			t.Fatalf("versions exited %d, want %d:\n%s%s", got, wantExit, &stdout, &stderr)
		}
		return stdout.String()
	}

	unmigrated := storetest.DatabaseURL(t)
	out := check(unmigrated, 1)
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
	out = check(migrated, 0)
	if !strings.HasSuffix(strings.TrimSpace(out), "versions: ok") {
		t.Errorf("control, a database with the expected migrations, does not read ok:\n%s", out)
	}

	if _, err := m.Pool.Exec(ctx, "update broker_schema_migrations set name = '0001_another_branch.up.sql' where version = 1"); err != nil {
		t.Fatalf("record another file under version 1: %v", err)
	}
	cmd := exec.CommandContext(ctx, buildBroker(t), versionsCommand)
	cmd.Env = append(append(os.Environ(), settings...), "BROKER_DATABASE_URL="+migrated)
	output, err := cmd.CombinedOutput()
	if exit := exitCodeOf(t, err); exit != 1 || !strings.Contains(string(output), "versions: REFUSED version 1 is recorded as 0001_another_branch.up.sql") {
		t.Errorf("broker versions against a row recording another file = exit %d, %s; want exit 1 and the refused row", exit, output)
	}
	var name string
	if err := m.Pool.QueryRow(ctx, "select name from broker_schema_migrations where version = 1").Scan(&name); err != nil {
		t.Fatal(err)
	}
	if name != "0001_another_branch.up.sql" {
		t.Errorf("the check changed the row it refused to %q; it must write nothing", name)
	}

	var stdout, stderr bytes.Buffer
	if exit := runSubcommand(ctx, []string{versionsCommand, "extra"}, &stdout, &stderr); exit != 2 || !strings.Contains(stderr.String(), "usage: broker versions, with no argument") {
		t.Errorf("broker versions extra = exit %d, %q; want exit 2 and the usage line", exit, &stderr)
	}
}
