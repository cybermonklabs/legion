package store

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// The child observes one complete fixture lifecycle without mixing its migration log with
// another parallel test. Each test still gets a different database, with no copied test rows.
func TestMigratedStoresCopyOneInitialSchemaAndNoTestState(t *testing.T) {
	t.Parallel()
	testDSN(t)
	const child = "LEGION_STORE_TEMPLATE_FIXTURE_CHILD"
	if os.Getenv(child) != "" {
		ctx := context.Background()
		first, second := migratedStore(t), migratedStore(t)
		if _, err := first.pool.Exec(ctx, "create table fixture_isolation (value integer)"); err != nil {
			t.Fatal(err)
		}
		third := migratedStore(t)
		var databases [3]string
		for i, s := range [...]*Store{first, second, third} {
			if err := s.pool.QueryRow(ctx, "select current_database()").Scan(&databases[i]); err != nil {
				t.Fatal(err)
			}
			for _, previous := range databases[:i] {
				if databases[i] == previous {
					t.Fatalf("clones share database %q", previous)
				}
			}
			if applied, err := s.Migrate(ctx); err != nil || applied != 0 {
				t.Fatalf("clone %d needs %d migrations: %v", i, applied, err)
			}
			if i == 0 {
				continue
			}
			var copied *string
			if err := s.pool.QueryRow(ctx, "select to_regclass('fixture_isolation')::text").Scan(&copied); err != nil {
				t.Fatal(err)
			}
			if copied != nil {
				t.Fatalf("clone %d copied the first test's schema changes", i)
			}
		}
		return
	}
	command := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.count=1")
	command.Env = append(os.Environ(), child+"=1")
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Run(); err != nil {
		t.Fatalf("the fixture child failed: %v\n%s%s", err, stdout.String(), stderr.String())
	}
	if builds := strings.Count(stderr.String(), "testpg: migrated template"); builds != 1 {
		t.Fatalf("three migrated fixtures built %d templates, want one; stderr:\n%s", builds, stderr.String())
	}
}
