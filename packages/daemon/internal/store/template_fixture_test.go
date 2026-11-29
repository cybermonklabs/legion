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
		first, second := migratedStore(t), migratedStore(t)
		if first == second {
			t.Fatal("the two fixtures share a store")
		}
		if _, err := first.pool.Exec(context.Background(), "create table fixture_isolation (value integer)"); err != nil {
			t.Fatal(err)
		}
		var copied *string
		if err := second.pool.QueryRow(context.Background(), "select to_regclass('fixture_isolation')::text").Scan(&copied); err != nil {
			t.Fatal(err)
		}
		if copied != nil {
			t.Fatal("the second fixture copied the first test's schema changes")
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
		t.Fatalf("two migrated fixtures built %d templates, want one; stderr:\n%s", builds, stderr.String())
	}
}
